# Phase 0: Foundation Implementation Plan

> **Status: waiting for the owner's approval. Do not start any task before the owner says so.**

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A Go repository that builds a `rezify` binary with a health-checked HTTP server, a tested queue contract with an in-memory driver, fake FCM/APNs/Web Push servers, an OpenAPI skeleton, CI, signed releases and the community files an open source project needs.

**Architecture:** One module, `github.com/rezify-labs/rezify`. `cmd/rezify` is a thin `main` that calls `internal/cli`. Each concern sits in its own package under `internal/` with one job per file. The queue contract (`internal/queue`) is an interface plus a shared contract test suite (`internal/queue/queuetest`) that every driver must pass. Phase 0 ships the in-memory driver; the Redis Streams driver is the first task of Phase 1. Fake providers live in `test/fakeproviders` so unit tests and load tests use the same fakes.

**Tech Stack:** Go 1.26, chi v5, slog, kin-openapi (tests only), golang.org/x/time/rate, golangci-lint v2, govulncheck, Redocly CLI, GoReleaser v2, cosign (keyless), syft, GitHub Actions, distroless.

**Spec:** `docs/specs/2026-11-25-rezify-core-design.md` (sections 4, 7.3, 8, 9.10, 10, 11, 12, 13). Project rules: `CLAUDE.md`.

## Global Constraints

- Module path `github.com/rezify-labs/rezify`. `go.mod` says `go 1.26`.
- Work on branch `feat/phase-0-foundation`. Open one PR into `main` at the end.
- **No commit without the owner's explicit OK for that commit.** Every "Commit" step below means: show `git diff --stat` and a one-line summary, ask, and run `git commit` only after a yes. No `Co-Authored-By` or any AI attribution. Commits use `Md Arif Ahammed Reza <mdarifahammedreza@gmail.com>`.
- Tests use the standard `testing` package only (no testify). The only runtime dependencies allowed in Phase 0: `github.com/go-chi/chi/v5`, `golang.org/x/time`. Test-only: `github.com/getkin/kin-openapi`.
- Every dependency, tool and GitHub Action is pinned: Go modules by exact version in `go.mod`, tools by exact version, actions by full commit SHA with the tag in a comment.
- Error messages and logs never contain secret values (env values, tokens, keys). They name the variable or field instead.
- Comments explain *why*, not *what*. Every exported identifier has a Go doc comment.
- Code is `gofmt`/`goimports` clean and passes `golangci-lint` with the repo config.

## Owner inputs needed before or during execution

1. Approve installing Go and tools into `~/.local` and adding `~/.local/go/bin:~/go/bin` to `PATH` in `~/.bashrc` (Task 1).
2. A contact email to publish in `SECURITY.md` and `CODE_OF_CONDUCT.md` (Task 10). A domain alias such as `security@rezify.dev` is better than a personal inbox.
3. Approval of the CLA text (Task 10). Rezify's CLA is a legal document; the plan only proposes a source.

## File structure

```
rezify/
  go.mod, go.sum
  Makefile                         build, test, lint, vuln, spec-lint, fakes, check
  .golangci.yml                    linter config
  Dockerfile                       release runtime image (distroless, non-root)
  .goreleaser.yaml                 release build, SBOM, signing, images
  README.md, CONTRIBUTING.md, CODE_OF_CONDUCT.md, SECURITY.md, CLA.md
  .github/
    workflows/ci.yml               test, lint, vuln, openapi lint, dependency review
    workflows/release.yml          tag -> signed release
    workflows/cla.yml              CLA signatures on PRs
    dependabot.yml                 gomod + github-actions updates
    CODEOWNERS
    ISSUE_TEMPLATE/bug_report.yml, feature_request.yml, config.yml
    PULL_REQUEST_TEMPLATE.md
  cmd/
    rezify/main.go                 signal handling, calls cli.Run
    rezify-fakes/main.go           runs the three fake providers for load tests
  internal/
    buildinfo/buildinfo.go         version, commit, date (set by ldflags)
    cli/cli.go                     command dispatch (version, serve, help)
    cli/roles.go                   role parsing
    cli/serve.go                   serve command, HTTP lifecycle
    config/config.go               REZIFY_* env loading and validation
    health/health.go               liveness and readiness handlers
    httpserver/server.go           router, middleware, timeouts
    queue/queue.go                 Driver interface, Message, Job, errors, backoff
    queue/queuetest/contract.go    contract suite every driver runs
    queue/memqueue/memqueue.go     in-memory driver
  openapi/
    rezify.yaml                    API contract (OpenAPI 3.0.3)
    embed.go                       go:embed of the contract
    redocly.yaml                   lint rules
  test/fakeproviders/
    core.go                        shared behaviour: latency, rate limit, failures, stats
    fcm.go, apns.go, webpush.go    one fake per provider
```

---

### Task 1: Toolchain, module and `rezify version`

**Files:**
- Create: `go.mod`, `cmd/rezify/main.go`, `internal/buildinfo/buildinfo.go`, `internal/cli/cli.go`, `internal/cli/roles.go`
- Test: `internal/cli/cli_test.go`, `internal/cli/roles_test.go`

**Interfaces:**
- Produces: `cli.Run(ctx context.Context, args []string, stdout, stderr io.Writer) error`; `cli.Role` with constants `RoleAPI`, `RolePlanner`, `RoleWorker`, `RoleScheduler`, `RoleRealtime`; `cli.ParseRoles(s string) ([]Role, error)`; `buildinfo.Version`, `buildinfo.Commit`, `buildinfo.Date`, `buildinfo.String() string`.

- [ ] **Step 0: Install Go and create the branch (owner approves the PATH change)**

```bash
GOVER=$(curl -s 'https://go.dev/dl/?mode=json' | grep -o '"version": *"go1\.26\.[0-9]*"' | head -1 | grep -o 'go1\.26\.[0-9]*')
echo "$GOVER"   # expect go1.26.x
mkdir -p ~/.local && curl -sSL "https://go.dev/dl/${GOVER}.linux-amd64.tar.gz" | tar -C ~/.local -xz
echo 'export PATH="$HOME/.local/go/bin:$HOME/go/bin:$PATH"' >> ~/.bashrc
export PATH="$HOME/.local/go/bin:$HOME/go/bin:$PATH"
go version      # expect go1.26.x linux/amd64
cd ~/work-space/rezify && git switch -c feat/phase-0-foundation
go mod init github.com/rezify-labs/rezify && go mod edit -go=1.26
```

- [ ] **Step 1: Write the failing tests**

`internal/cli/roles_test.go`:

```go
package cli

import (
	"slices"
	"testing"
)

func TestParseRoles(t *testing.T) {
	all := []Role{RoleAPI, RolePlanner, RoleWorker, RoleScheduler, RoleRealtime}
	tests := []struct {
		in      string
		want    []Role
		wantErr bool
	}{
		{in: "all", want: all},
		{in: "worker,api", want: []Role{RoleAPI, RoleWorker}},
		{in: "api,api", want: []Role{RoleAPI}},
		{in: " api , worker ", want: []Role{RoleAPI, RoleWorker}},
		{in: "api,all", want: all},
		{in: "", wantErr: true},
		{in: "api,bogus", wantErr: true},
	}
	for _, tt := range tests {
		got, err := ParseRoles(tt.in)
		if tt.wantErr {
			if err == nil {
				t.Errorf("ParseRoles(%q) = %v, want error", tt.in, got)
			}
			continue
		}
		if err != nil {
			t.Errorf("ParseRoles(%q) error: %v", tt.in, err)
			continue
		}
		if !slices.Equal(got, tt.want) {
			t.Errorf("ParseRoles(%q) = %v, want %v", tt.in, got, tt.want)
		}
	}
}
```

`internal/cli/cli_test.go`:

```go
package cli

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"
)

func TestRunVersion(t *testing.T) {
	var out bytes.Buffer
	if err := Run(context.Background(), []string{"version"}, &out, io.Discard); err != nil {
		t.Fatalf("version: %v", err)
	}
	if !strings.HasPrefix(out.String(), "rezify dev (") {
		t.Fatalf("version output = %q", out.String())
	}
}

func TestRunRejectsUnknownCommand(t *testing.T) {
	err := Run(context.Background(), []string{"nope"}, io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), `"nope"`) {
		t.Fatalf("err = %v, want unknown command error", err)
	}
}

func TestRunWithoutCommandFails(t *testing.T) {
	if err := Run(context.Background(), nil, io.Discard, io.Discard); err == nil {
		t.Fatal("want error when no command is given")
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test ./internal/cli/...`
Expected: FAIL with `undefined: ParseRoles`, `undefined: Run`.

- [ ] **Step 3: Write the implementation**

`internal/buildinfo/buildinfo.go`:

```go
// Package buildinfo holds values the release build injects with -ldflags.
package buildinfo

// Set at link time; the defaults mark a local development build.
var (
	Version = "dev"
	Commit  = "none"
	Date    = "unknown"
)

// String formats the build information for `rezify version` and logs.
func String() string {
	return Version + " (" + Commit + ", " + Date + ")"
}
```

`internal/cli/roles.go`:

```go
package cli

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Role is one part of Rezify that a process can run. Small installs run all of them.
type Role string

// The roles from the core design (section 4).
const (
	RoleAPI       Role = "api"
	RolePlanner   Role = "planner"
	RoleWorker    Role = "worker"
	RoleScheduler Role = "scheduler"
	RoleRealtime  Role = "realtime"
)

var allRoles = []Role{RoleAPI, RolePlanner, RoleWorker, RoleScheduler, RoleRealtime}

// ParseRoles turns "api,worker" or "all" into a de-duplicated list in canonical order.
func ParseRoles(s string) ([]Role, error) {
	if strings.TrimSpace(s) == "" {
		return nil, errors.New("no roles given")
	}
	want := map[Role]bool{}
	for _, part := range strings.Split(s, ",") {
		r := Role(strings.TrimSpace(part))
		if r == "all" {
			for _, a := range allRoles {
				want[a] = true
			}
			continue
		}
		if !slices.Contains(allRoles, r) {
			return nil, fmt.Errorf("unknown role %q", r)
		}
		want[r] = true
	}
	out := make([]Role, 0, len(want))
	for _, r := range allRoles {
		if want[r] {
			out = append(out, r)
		}
	}
	return out, nil
}
```

`internal/cli/cli.go`:

```go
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
```

`cmd/rezify/main.go`:

```go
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
	err := cli.Run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "rezify:", err)
		os.Exit(1)
	}
}
```

- [ ] **Step 4: Run the tests to verify they pass**

Run: `go test ./internal/... && go run ./cmd/rezify version`
Expected: PASS, then `rezify dev (none, unknown)`.

- [ ] **Step 5: Commit (owner OK first)**

```bash
git add go.mod cmd/rezify internal/buildinfo internal/cli
git commit -m "feat: add rezify binary with version command and role parsing"
```

---

### Task 2: Configuration from environment

**Files:**
- Create: `internal/config/config.go`
- Test: `internal/config/config_test.go`

**Interfaces:**
- Produces: `config.Config{HTTPAddr string; LogLevel slog.Level; QueueDriver config.QueueDriver; RedisURL string; ShutdownTimeout time.Duration}`; `config.QueueRedis`, `config.QueueMemory`; `config.Load(getenv func(string) string) (config.Config, error)`.

- [ ] **Step 1: Write the failing tests**

`internal/config/config_test.go`:

```go
package config

import (
	"log/slog"
	"strings"
	"testing"
	"time"
)

func env(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestDefaultsWithMemoryDriver(t *testing.T) {
	c, err := Load(env(map[string]string{"REZIFY_QUEUE_DRIVER": "memory"}))
	if err != nil {
		t.Fatal(err)
	}
	if c.HTTPAddr != ":8080" || c.LogLevel != slog.LevelInfo || c.QueueDriver != QueueMemory || c.ShutdownTimeout != 30*time.Second {
		t.Fatalf("unexpected defaults: %+v", c)
	}
}

func TestRedisDriverNeedsURL(t *testing.T) {
	_, err := Load(env(nil))
	if err == nil || !strings.Contains(err.Error(), "REZIFY_REDIS_URL") {
		t.Fatalf("err = %v, want REZIFY_REDIS_URL error", err)
	}
}

func TestValidRedisConfig(t *testing.T) {
	c, err := Load(env(map[string]string{
		"REZIFY_REDIS_URL":        "rediss://:pw@redis.internal:6380/0",
		"REZIFY_LOG_LEVEL":        "debug",
		"REZIFY_HTTP_ADDR":        "127.0.0.1:9000",
		"REZIFY_SHUTDOWN_TIMEOUT": "45s",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if c.QueueDriver != QueueRedis || c.LogLevel != slog.LevelDebug || c.HTTPAddr != "127.0.0.1:9000" || c.ShutdownTimeout != 45*time.Second {
		t.Fatalf("unexpected config: %+v", c)
	}
}

func TestReportsEveryProblemAtOnce(t *testing.T) {
	_, err := Load(env(map[string]string{
		"REZIFY_LOG_LEVEL":        "loud",
		"REZIFY_QUEUE_DRIVER":     "kafka",
		"REZIFY_SHUTDOWN_TIMEOUT": "-1s",
	}))
	if err == nil {
		t.Fatal("want error")
	}
	for _, name := range []string{"REZIFY_LOG_LEVEL", "REZIFY_QUEUE_DRIVER", "REZIFY_SHUTDOWN_TIMEOUT"} {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("error does not mention %s: %v", name, err)
		}
	}
}

func TestErrorsNeverEchoSecrets(t *testing.T) {
	_, err := Load(env(map[string]string{"REZIFY_REDIS_URL": "http://:s3cret-pass@host:6379"}))
	if err == nil {
		t.Fatal("want error for non-redis scheme")
	}
	if strings.Contains(err.Error(), "s3cret-pass") {
		t.Fatalf("error leaks the secret: %v", err)
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test ./internal/config/...`
Expected: FAIL with `undefined: Load`.

- [ ] **Step 3: Write the implementation**

`internal/config/config.go`:

```go
// Package config loads Rezify's settings from REZIFY_* environment variables.
package config

import (
	"errors"
	"log/slog"
	"net/url"
	"time"
)

// QueueDriver selects the queue implementation (see internal/queue).
type QueueDriver string

// Supported queue drivers. memory loses jobs on restart and is meant for tests and local runs.
const (
	QueueRedis  QueueDriver = "redis"
	QueueMemory QueueDriver = "memory"
)

// Config is the validated process configuration.
type Config struct {
	HTTPAddr        string
	LogLevel        slog.Level
	QueueDriver     QueueDriver
	RedisURL        string
	ShutdownTimeout time.Duration
}

// Load reads settings through getenv and reports every problem at once, so an operator
// fixes the whole file in one pass. Messages name the variable, never its value,
// because values such as REZIFY_REDIS_URL can hold passwords.
func Load(getenv func(string) string) (Config, error) {
	c := Config{
		HTTPAddr:        ":8080",
		LogLevel:        slog.LevelInfo,
		QueueDriver:     QueueRedis,
		ShutdownTimeout: 30 * time.Second,
	}
	var errs []error

	if v := getenv("REZIFY_HTTP_ADDR"); v != "" {
		c.HTTPAddr = v
	}
	if v := getenv("REZIFY_LOG_LEVEL"); v != "" {
		if err := c.LogLevel.UnmarshalText([]byte(v)); err != nil {
			errs = append(errs, errors.New("REZIFY_LOG_LEVEL must be debug, info, warn or error"))
		}
	}
	if v := getenv("REZIFY_QUEUE_DRIVER"); v != "" {
		switch QueueDriver(v) {
		case QueueRedis, QueueMemory:
			c.QueueDriver = QueueDriver(v)
		default:
			errs = append(errs, errors.New("REZIFY_QUEUE_DRIVER must be redis or memory"))
		}
	}
	c.RedisURL = getenv("REZIFY_REDIS_URL")
	if c.RedisURL != "" {
		u, err := url.Parse(c.RedisURL)
		if err != nil || (u.Scheme != "redis" && u.Scheme != "rediss") {
			errs = append(errs, errors.New("REZIFY_REDIS_URL must be a redis:// or rediss:// URL"))
		}
	}
	if c.QueueDriver == QueueRedis && c.RedisURL == "" {
		errs = append(errs, errors.New("REZIFY_REDIS_URL is required when REZIFY_QUEUE_DRIVER is redis"))
	}
	if v := getenv("REZIFY_SHUTDOWN_TIMEOUT"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 {
			errs = append(errs, errors.New("REZIFY_SHUTDOWN_TIMEOUT must be a positive duration such as 30s"))
		} else {
			c.ShutdownTimeout = d
		}
	}
	return c, errors.Join(errs...)
}
```

- [ ] **Step 4: Run the tests to verify they pass**

Run: `go test ./internal/config/...`
Expected: PASS (5 tests).

- [ ] **Step 5: Commit (owner OK first)**

```bash
git add internal/config
git commit -m "feat: load and validate REZIFY_* configuration"
```

---

### Task 3: Health checks, HTTP server and `rezify serve`

**Files:**
- Create: `internal/health/health.go`, `internal/httpserver/server.go`, `internal/cli/serve.go`
- Modify: `internal/cli/cli.go` (add the `serve` command to `usage` and the switch)
- Test: `internal/health/health_test.go`, `internal/httpserver/server_test.go`, `internal/cli/serve_test.go`

**Interfaces:**
- Consumes: `config.Load`, `cli.ParseRoles`, `buildinfo.Version`.
- Produces: `health.Check{Name string; Run func(ctx context.Context) error}`; `health.Liveness() http.Handler`; `health.Readiness(checks []health.Check, timeout time.Duration, log *slog.Logger) http.Handler`; `httpserver.Options{Addr string; Logger *slog.Logger; Checks []health.Check}`; `httpserver.NewRouter(o Options) chi.Router`; `httpserver.New(o Options) *http.Server`.

- [ ] **Step 1: Add dependencies**

```bash
go get github.com/go-chi/chi/v5@latest
```

- [ ] **Step 2: Write the failing tests**

`internal/health/health_test.go`:

```go
package health

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

var quiet = slog.New(slog.DiscardHandler)

func get(t *testing.T, h http.Handler) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	return rec
}

func TestLiveness(t *testing.T) {
	rec := get(t, Liveness())
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"ok"`) {
		t.Fatalf("got %d %s", rec.Code, rec.Body.String())
	}
}

func TestReadinessAllPass(t *testing.T) {
	ok := func(context.Context) error { return nil }
	rec := get(t, Readiness([]Check{{"db", ok}, {"redis", ok}}, time.Second, quiet))
	if rec.Code != http.StatusOK {
		t.Fatalf("code = %d", rec.Code)
	}
}

func TestReadinessFailureHidesErrorText(t *testing.T) {
	bad := func(context.Context) error { return errors.New("dial postgres://admin:hunter2@db") }
	rec := get(t, Readiness([]Check{{"db", bad}}, time.Second, quiet))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("code = %d", rec.Code)
	}
	var body struct {
		Status string            `json:"status"`
		Checks map[string]string `json:"checks"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Status != "fail" || body.Checks["db"] != "fail" {
		t.Fatalf("body = %+v", body)
	}
	if strings.Contains(rec.Body.String(), "hunter2") {
		t.Fatal("readiness response leaks the check error")
	}
}

func TestReadinessTimesOutHangingCheck(t *testing.T) {
	hang := func(ctx context.Context) error { <-make(chan struct{}); return nil }
	start := time.Now()
	rec := get(t, Readiness([]Check{{"slow", hang}}, 100*time.Millisecond, quiet))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("code = %d", rec.Code)
	}
	if time.Since(start) > time.Second {
		t.Fatal("readiness waited for a hanging check")
	}
}
```

`internal/httpserver/server_test.go`:

```go
package httpserver

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHealthRoutes(t *testing.T) {
	r := NewRouter(Options{Logger: slog.New(slog.DiscardHandler)})
	for _, path := range []string{"/healthz", "/readyz"} {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Errorf("%s = %d", path, rec.Code)
		}
	}
}

func TestUnknownRouteIs404(t *testing.T) {
	r := NewRouter(Options{Logger: slog.New(slog.DiscardHandler)})
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/nope", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("code = %d", rec.Code)
	}
}

func TestAccessLogOmitsQueryString(t *testing.T) {
	var buf bytes.Buffer
	r := NewRouter(Options{Logger: slog.New(slog.NewJSONHandler(&buf, nil))})
	r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/healthz?token=abc123", nil))
	if !strings.Contains(buf.String(), `"path":"/healthz"`) {
		t.Fatalf("access log missing path: %s", buf.String())
	}
	if strings.Contains(buf.String(), "abc123") {
		t.Fatalf("access log leaks the query string: %s", buf.String())
	}
}

func TestServerHasTimeouts(t *testing.T) {
	s := New(Options{Addr: ":0", Logger: slog.New(slog.DiscardHandler)})
	if s.ReadHeaderTimeout == 0 || s.ReadTimeout == 0 || s.IdleTimeout == 0 {
		t.Fatalf("missing timeouts: %+v", s)
	}
}
```

`internal/cli/serve_test.go`:

```go
package cli

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/rezify-labs/rezify/internal/httpserver"
)

func TestRunServerServesUntilCancelled(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	quiet := slog.New(slog.DiscardHandler)
	srv := httpserver.New(httpserver.Options{Addr: ln.Addr().String(), Logger: quiet})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- runServer(ctx, srv, ln, 5*time.Second, quiet) }()

	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://"+ln.Addr().String()+"/healthz", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("healthz = %d", resp.StatusCode)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("runServer returned %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("server did not stop")
	}
}

func TestServeRejectsBadConfig(t *testing.T) {
	t.Setenv("REZIFY_QUEUE_DRIVER", "bogus")
	err := Run(context.Background(), []string{"serve"}, io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "REZIFY_QUEUE_DRIVER") {
		t.Fatalf("err = %v", err)
	}
}

func TestServeNeedsAPIRole(t *testing.T) {
	t.Setenv("REZIFY_QUEUE_DRIVER", "memory")
	err := Run(context.Background(), []string{"serve", "--roles", "worker"}, io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "api role") {
		t.Fatalf("err = %v", err)
	}
}
```

- [ ] **Step 3: Run the tests to verify they fail**

Run: `go test ./internal/...`
Expected: FAIL with `undefined: Liveness`, `undefined: NewRouter`, `undefined: runServer`.

- [ ] **Step 4: Write the implementation**

`internal/health/health.go`:

```go
// Package health serves the liveness and readiness probes.
package health

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"
)

// Check is one dependency probe used by readiness (Postgres, Redis, migrations...).
type Check struct {
	Name string
	Run  func(ctx context.Context) error
}

type report struct {
	Status string            `json:"status"`
	Checks map[string]string `json:"checks,omitempty"`
}

var errTimedOut = errors.New("check timed out")

// Liveness answers 200 while the process can serve HTTP. It checks no dependency,
// so an orchestrator never restarts Rezify because Postgres is briefly down.
func Liveness() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, report{Status: "ok"})
	})
}

// Readiness runs all checks in parallel under one timeout. Failing checks are named
// in the response but their errors only go to the log: they can hold DSNs and hosts.
func Readiness(checks []Check, timeout time.Duration, log *slog.Logger) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), timeout)
		defer cancel()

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
				log.Warn("readiness check failed", "check", c.Name, "err", errs[i])
				continue
			}
			rep.Checks[c.Name] = "ok"
		}
		writeJSON(w, code, rep)
	})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
```

`internal/httpserver/server.go`:

```go
// Package httpserver builds Rezify's HTTP router and server.
package httpserver

import (
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	"github.com/rezify-labs/rezify/internal/health"
)

// Options configures the HTTP server.
type Options struct {
	Addr   string
	Logger *slog.Logger
	Checks []health.Check
}

// NewRouter builds the routes. Later phases mount the public API under /v1.
// middleware.RealIP is deliberately not used: it trusts X-Forwarded-For from anyone,
// and client IPs feed rate limits. A trusted-proxy setting comes with the API in Phase 1.
func NewRouter(o Options) chi.Router {
	r := chi.NewRouter()
	r.Use(middleware.RequestID)
	r.Use(middleware.Recoverer)
	r.Use(accessLog(o.Logger))
	r.Method(http.MethodGet, "/healthz", health.Liveness())
	r.Method(http.MethodGet, "/readyz", health.Readiness(o.Checks, 2*time.Second, o.Logger))
	return r
}

// New wraps the router in a server with timeouts that protect against slow clients.
// The realtime role (SSE) will need its own server without WriteTimeout.
func New(o Options) *http.Server {
	return &http.Server{
		Addr:              o.Addr,
		Handler:           NewRouter(o),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    64 << 10,
	}
}

// accessLog logs the path only: query strings can carry tokens.
func accessLog(l *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ww := middleware.NewWrapResponseWriter(w, r.ProtoMajor)
			start := time.Now()
			next.ServeHTTP(ww, r)
			l.Info("http",
				"method", r.Method,
				"path", r.URL.Path,
				"status", ww.Status(),
				"dur_ms", time.Since(start).Milliseconds(),
				"req_id", middleware.GetReqID(r.Context()),
			)
		})
	}
}
```

`internal/cli/serve.go`:

```go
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

	"github.com/rezify-labs/rezify/internal/buildinfo"
	"github.com/rezify-labs/rezify/internal/config"
	"github.com/rezify-labs/rezify/internal/httpserver"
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

	ln, err := net.Listen("tcp", cfg.HTTPAddr)
	if err != nil {
		return fmt.Errorf("listen on REZIFY_HTTP_ADDR: %w", err)
	}
	srv := httpserver.New(httpserver.Options{Addr: cfg.HTTPAddr, Logger: log})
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
```

Modify `internal/cli/cli.go`: add `serve` to `usage` and a case to the switch:

```go
const usage = `Usage: rezify <command> [flags]

Commands:
  serve     Run Rezify roles (flag: --roles, default all)
  version   Print the build version
  help      Show this help
`
```

```go
	case "serve":
		return serve(ctx, args[1:], stderr)
```

- [ ] **Step 5: Run the tests to verify they pass**

Run: `go test -race ./internal/...`
Expected: PASS.

Manual check:

```bash
REZIFY_QUEUE_DRIVER=memory REZIFY_HTTP_ADDR=127.0.0.1:8080 go run ./cmd/rezify serve --roles api &
curl -s localhost:8080/healthz   # {"status":"ok"}
curl -s localhost:8080/readyz    # {"status":"ok"}
kill %1                          # logs "shutting down", exits 0
```

- [ ] **Step 6: Commit (owner OK first)**

```bash
git add go.mod go.sum internal/health internal/httpserver internal/cli
git commit -m "feat: serve command with health probes and graceful shutdown"
```

---

### Task 4: OpenAPI skeleton with drift test

The spec says OpenAPI 3.1, but oapi-codegen and kin-openapi do not fully support 3.1. This plan uses **3.0.3**. Step 6 updates the spec to match.

**Files:**
- Create: `openapi/rezify.yaml`, `openapi/embed.go`, `openapi/redocly.yaml`
- Modify: `docs/specs/2026-11-25-rezify-core-design.md` (section 11, "API contract" row)
- Test: `internal/httpserver/spec_drift_test.go`

**Interfaces:**
- Consumes: `httpserver.NewRouter`.
- Produces: `openapi.Spec []byte` (embedded contract).

- [ ] **Step 1: Write the failing test**

```bash
go get github.com/getkin/kin-openapi@latest
```

`internal/httpserver/spec_drift_test.go`:

```go
package httpserver

import (
	"context"
	"log/slog"
	"net/http"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/go-chi/chi/v5"

	"github.com/rezify-labs/rezify/openapi"
)

// The contract and the router must list exactly the same operations, so the
// published API never drifts from what the server really serves.
func TestRoutesMatchOpenAPI(t *testing.T) {
	doc, err := openapi3.NewLoader().LoadFromData(openapi.Spec)
	if err != nil {
		t.Fatalf("load spec: %v", err)
	}
	if err := doc.Validate(context.Background()); err != nil {
		t.Fatalf("invalid spec: %v", err)
	}
	inSpec := map[string]bool{}
	for path, item := range doc.Paths.Map() {
		for method := range item.Operations() {
			inSpec[method+" "+path] = true
		}
	}
	inRouter := map[string]bool{}
	walk := func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		inRouter[method+" "+route] = true
		return nil
	}
	if err := chi.Walk(NewRouter(Options{Logger: slog.New(slog.DiscardHandler)}), walk); err != nil {
		t.Fatal(err)
	}
	for op := range inRouter {
		if !inSpec[op] {
			t.Errorf("route %s is served but missing from openapi/rezify.yaml", op)
		}
	}
	for op := range inSpec {
		if !inRouter[op] {
			t.Errorf("operation %s is in openapi/rezify.yaml but not served", op)
		}
	}
}
```

- [ ] **Step 2: Run the test to verify it fails**

Run: `go test ./internal/httpserver/...`
Expected: FAIL with `no required module provides package github.com/rezify-labs/rezify/openapi`.

- [ ] **Step 3: Write the contract**

`openapi/embed.go`:

```go
// Package openapi embeds the API contract so the server, tests and SDK generators read one file.
package openapi

import _ "embed"

// Spec is the OpenAPI document in openapi/rezify.yaml.
//
//go:embed rezify.yaml
var Spec []byte
```

`openapi/rezify.yaml`:

```yaml
openapi: 3.0.3
info:
  title: Rezify API
  version: 0.1.0
  description: Rezify open source notification platform.
  license:
    name: AGPL-3.0-only
    url: https://www.gnu.org/licenses/agpl-3.0.html
servers:
  - url: http://localhost:8080
security:
  - serviceKey: []
tags:
  - name: system
    description: Probes for load balancers and orchestrators.
paths:
  /healthz:
    get:
      operationId: getLiveness
      summary: Liveness probe
      tags: [system]
      security: []
      responses:
        "200":
          description: The process is serving HTTP.
          content:
            application/json:
              schema:
                $ref: "#/components/schemas/HealthReport"
  /readyz:
    get:
      operationId: getReadiness
      summary: Readiness probe
      tags: [system]
      security: []
      responses:
        "200":
          description: All dependencies are reachable.
          content:
            application/json:
              schema:
                $ref: "#/components/schemas/HealthReport"
        "503":
          description: At least one dependency failed. Failing checks are named, errors are not shown.
          content:
            application/json:
              schema:
                $ref: "#/components/schemas/HealthReport"
components:
  securitySchemes:
    serviceKey:
      type: http
      scheme: bearer
      description: Service API key (rzf_live_... or rzf_test_...).
    appKey:
      type: apiKey
      in: header
      name: X-Rezify-App-Key
      description: Public app key used by client SDKs. Identifies an environment, grants nothing on its own.
  schemas:
    HealthReport:
      type: object
      required: [status]
      properties:
        status:
          type: string
          enum: [ok, fail]
        checks:
          type: object
          additionalProperties:
            type: string
            enum: [ok, fail]
    Error:
      type: object
      required: [code, message]
      properties:
        code:
          type: string
          description: Stable machine-readable error code.
        message:
          type: string
          description: Human-readable message. Never contains ids or secrets.
        requestId:
          type: string
```

`openapi/redocly.yaml`:

```yaml
extends:
  - recommended
rules:
  # Health probes take no input, so they have no 4xx responses.
  operation-4xx-response: off
```

- [ ] **Step 4: Run the tests and lint the contract**

```bash
go test ./internal/httpserver/...
REDOCLY_VERSION=$(npm view @redocly/cli version) && echo "$REDOCLY_VERSION"
npx --yes "@redocly/cli@${REDOCLY_VERSION}" lint --config openapi/redocly.yaml openapi/rezify.yaml
```

Expected: test PASS. Redocly reports `Woohoo! Your API description is valid.` Record `REDOCLY_VERSION` for the Makefile and CI in Task 8.

- [ ] **Step 5: Prove the drift test works**

Temporarily remove the `/readyz` block from `openapi/rezify.yaml` and run `go test ./internal/httpserver/...`.
Expected: FAIL with `route GET /readyz is served but missing from openapi/rezify.yaml`. Restore the block, then the test passes again.

- [ ] **Step 6: Update the spec**

In `docs/specs/2026-11-25-rezify-core-design.md`, section 11, replace the "API contract" row with:

```markdown
| API contract | OpenAPI 3.0.3 first, server stubs via oapi-codegen | 3.0.3 because oapi-codegen and kin-openapi do not fully support 3.1. A drift test keeps the router and the contract in sync |
```

- [ ] **Step 7: Commit (owner OK first)**

```bash
git add go.mod go.sum openapi internal/httpserver/spec_drift_test.go docs/specs
git commit -m "feat: add OpenAPI contract with route drift test"
```

---

### Task 5: Queue contract, contract test suite and in-memory driver

**Files:**
- Create: `internal/queue/queue.go`, `internal/queue/queuetest/contract.go`, `internal/queue/memqueue/memqueue.go`
- Test: `internal/queue/queue_test.go`, `internal/queue/memqueue/memqueue_test.go`

**Interfaces:**
- Produces (Phase 1's Redis driver and all workers depend on these exact names):
  - `queue.Lane` with `queue.LaneTransactional`, `queue.LaneBulk`, method `Valid() bool`
  - `queue.Message{Queue string; Lane queue.Lane; Kind string; Payload []byte; Delay time.Duration; UniqueKey string}`, method `Validate() error`
  - `queue.Job{ID, Queue string; Lane Lane; Kind string; Payload []byte; Attempt int}`
  - `queue.Handler func(ctx context.Context, job Job) error`
  - `queue.ConsumeOptions{Queue string; Concurrency, MaxAttempts int; VisibilityTimeout time.Duration; Backoff func(attempt int) time.Duration}`, method `Normalize() ConsumeOptions`
  - `queue.Driver` interface: `Enqueue(ctx, Message) (string, error)`, `Consume(ctx, ConsumeOptions, Handler) error`, `DeadLetters(ctx, queue string, limit int) ([]Job, error)`, `Close() error`
  - `queue.ErrDuplicate`, `queue.RetryAfter(d) error`, `queue.RetryDelay(err) (time.Duration, bool)`, `queue.Permanent(err) error`, `queue.IsPermanent(err) bool`, `queue.DefaultBackoff(attempt int) time.Duration`
  - `queuetest.Run(t *testing.T, newDriver func(t *testing.T) queue.Driver)`
  - `memqueue.New() *memqueue.Driver`

**Contract (what every driver must do):**

1. At-least-once delivery. A job acked by a `nil` handler result is never delivered again.
2. A handler error retries after `Backoff(attempt)`. `RetryAfter(d)` retries after `d`. After `MaxAttempts` deliveries the job goes to the dead-letter queue. A `Permanent` error goes there at once.
3. `Delay` holds a job back until the delay has passed.
4. Transactional jobs are always fetched before bulk jobs of the same queue.
5. While a job with a `UniqueKey` is pending, a second `Enqueue` with that key returns `ErrDuplicate`. After ack or dead-letter the key is free again.
6. A job held longer than `VisibilityTimeout` without a result (crashed or stuck consumer) is delivered again with `Attempt` + 1. A late result from the old delivery is ignored.
7. With several consumers, no successful job is delivered twice.
8. `Consume` returns after its context is cancelled and its in-flight handlers have returned. A handler error caused by cancellation leaves the job unacked.

- [ ] **Step 1: Write the failing unit tests for the shared helpers**

`internal/queue/queue_test.go`:

```go
package queue

import (
	"errors"
	"testing"
	"time"
)

func TestMessageValidate(t *testing.T) {
	ok := Message{Queue: "plan", Lane: LaneBulk, Kind: "plan"}
	if err := ok.Validate(); err != nil {
		t.Fatalf("valid message rejected: %v", err)
	}
	bad := []Message{
		{Lane: LaneBulk, Kind: "k"},
		{Queue: "q", Lane: "urgent", Kind: "k"},
		{Queue: "q", Lane: LaneBulk},
		{Queue: "q", Lane: LaneBulk, Kind: "k", Delay: -time.Second},
	}
	for _, m := range bad {
		if m.Validate() == nil {
			t.Errorf("invalid message accepted: %+v", m)
		}
	}
}

func TestErrorHelpers(t *testing.T) {
	d, ok := RetryDelay(RetryAfter(3 * time.Second))
	if !ok || d != 3*time.Second {
		t.Fatalf("RetryDelay = %v %v", d, ok)
	}
	if _, ok := RetryDelay(errors.New("x")); ok {
		t.Fatal("plain error reported a retry delay")
	}
	base := errors.New("bad token")
	p := Permanent(base)
	if !IsPermanent(p) || !errors.Is(p, base) {
		t.Fatal("Permanent must be detectable and unwrap to the cause")
	}
}

func TestDefaultBackoffBounds(t *testing.T) {
	for attempt := 1; attempt <= 20; attempt++ {
		d := DefaultBackoff(attempt)
		if d <= 0 || d > 5*time.Minute {
			t.Fatalf("attempt %d: backoff %v out of (0, 5m]", attempt, d)
		}
	}
}

func TestNormalizeFillsDefaults(t *testing.T) {
	o := ConsumeOptions{Queue: "q"}.Normalize()
	if o.Concurrency != 1 || o.MaxAttempts != 5 || o.VisibilityTimeout != 5*time.Minute || o.Backoff == nil {
		t.Fatalf("defaults not applied: %+v", o)
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test ./internal/queue/...`
Expected: FAIL with `undefined: Message`.

- [ ] **Step 3: Write `internal/queue/queue.go`**

```go
// Package queue defines the job queue contract that every driver implements.
// Delivery is at-least-once, so handlers must be idempotent.
package queue

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"time"
)

// Lane separates urgent work from bulk work inside one queue.
type Lane string

// Transactional jobs (OTP, payment) are always fetched before bulk jobs.
const (
	LaneTransactional Lane = "transactional"
	LaneBulk          Lane = "bulk"
)

// Valid reports whether l is a known lane.
func (l Lane) Valid() bool { return l == LaneTransactional || l == LaneBulk }

// Message is a job to enqueue.
type Message struct {
	Queue     string        // logical queue, e.g. "plan" or "deliver.fcm"
	Lane      Lane          //
	Kind      string        // what the handler should do with Payload
	Payload   []byte        //
	Delay     time.Duration // 0 means ready now
	UniqueKey string        // optional: rejects duplicates while a job with this key is pending
}

// Validate checks the fields every driver relies on.
func (m Message) Validate() error {
	switch {
	case m.Queue == "":
		return errors.New("queue: message needs a queue name")
	case !m.Lane.Valid():
		return fmt.Errorf("queue: unknown lane %q", m.Lane)
	case m.Kind == "":
		return errors.New("queue: message needs a kind")
	case m.Delay < 0:
		return errors.New("queue: delay cannot be negative")
	}
	return nil
}

// Job is one delivery of a message to a handler.
type Job struct {
	ID      string
	Queue   string
	Lane    Lane
	Kind    string
	Payload []byte
	Attempt int // 1 on the first delivery, +1 on every redelivery
}

// Handler processes a job. nil acks it; see RetryAfter and Permanent for the other outcomes.
type Handler func(ctx context.Context, job Job) error

// ConsumeOptions configures one consumer.
type ConsumeOptions struct {
	Queue             string
	Concurrency       int                              // handlers running at once
	MaxAttempts       int                              // deliveries before dead-lettering
	VisibilityTimeout time.Duration                    // a job held longer than this is redelivered
	Backoff           func(attempt int) time.Duration  // delay before the next attempt
}

// Normalize fills unset options with safe defaults.
func (o ConsumeOptions) Normalize() ConsumeOptions {
	if o.Concurrency < 1 {
		o.Concurrency = 1
	}
	if o.MaxAttempts < 1 {
		o.MaxAttempts = 5
	}
	if o.VisibilityTimeout <= 0 {
		o.VisibilityTimeout = 5 * time.Minute
	}
	if o.Backoff == nil {
		o.Backoff = DefaultBackoff
	}
	return o
}

// Driver is a queue backend. Every implementation must pass queuetest.Run.
type Driver interface {
	// Enqueue stores a message and returns its job ID, or ErrDuplicate.
	Enqueue(ctx context.Context, m Message) (string, error)
	// Consume runs h on jobs from o.Queue until ctx is cancelled, then waits for
	// in-flight handlers. Transactional jobs are fetched before bulk jobs.
	Consume(ctx context.Context, o ConsumeOptions, h Handler) error
	// DeadLetters lists up to limit jobs that exhausted their attempts.
	DeadLetters(ctx context.Context, queue string, limit int) ([]Job, error)
	// Close releases the driver's resources.
	Close() error
}

// ErrDuplicate means a job with the same UniqueKey is still pending.
var ErrDuplicate = errors.New("queue: a job with this unique key is already pending")

type retryAfterError struct{ d time.Duration }

func (e retryAfterError) Error() string { return "queue: retry after " + e.d.String() }

// RetryAfter asks for redelivery after d, for example when a provider answers 429 with Retry-After.
func RetryAfter(d time.Duration) error { return retryAfterError{d} }

// RetryDelay reports the delay requested with RetryAfter.
func RetryDelay(err error) (time.Duration, bool) {
	var r retryAfterError
	if errors.As(err, &r) {
		return r.d, true
	}
	return 0, false
}

type permanentError struct{ err error }

func (e permanentError) Error() string { return e.err.Error() }
func (e permanentError) Unwrap() error { return e.err }

// Permanent marks a failure that retrying cannot fix; the job goes to the dead-letter queue.
func Permanent(err error) error { return permanentError{err} }

// IsPermanent reports whether err was wrapped with Permanent.
func IsPermanent(err error) bool {
	var p permanentError
	return errors.As(err, &p)
}

// DefaultBackoff is exponential with full jitter (1s, 2s, 4s... capped at 5m), so retries
// from many workers do not hit a recovering provider at the same moment.
func DefaultBackoff(attempt int) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	ceiling := 5 * time.Minute
	d := time.Second
	for i := 1; i < attempt && d < ceiling; i++ {
		d *= 2
	}
	d = min(d, ceiling)
	return time.Duration(rand.Int64N(int64(d))) + 1 //nolint:gosec // jitter, not security
}
```

- [ ] **Step 4: Run the helper tests**

Run: `go test ./internal/queue/`
Expected: PASS.

- [ ] **Step 5: Write the contract suite `internal/queue/queuetest/contract.go`**

```go
// Package queuetest holds the contract suite every queue.Driver must pass.
package queuetest

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rezify-labs/rezify/internal/queue"
)

// Run checks a driver against the queue contract. newDriver must return a fresh,
// empty driver; queue names are unique per subtest, so drivers may share a backend.
func Run(t *testing.T, newDriver func(t *testing.T) queue.Driver) {
	t.Run("delivers once and acks", func(t *testing.T) { testAck(t, newDriver(t)) })
	t.Run("retries after a handler error", func(t *testing.T) { testRetry(t, newDriver(t)) })
	t.Run("dead-letters after max attempts", func(t *testing.T) { testDeadLetter(t, newDriver(t)) })
	t.Run("dead-letters permanent errors at once", func(t *testing.T) { testPermanent(t, newDriver(t)) })
	t.Run("honours RetryAfter", func(t *testing.T) { testRetryAfter(t, newDriver(t)) })
	t.Run("honours enqueue delay", func(t *testing.T) { testDelay(t, newDriver(t)) })
	t.Run("serves transactional before bulk", func(t *testing.T) { testLanePriority(t, newDriver(t)) })
	t.Run("rejects duplicate unique keys while pending", func(t *testing.T) { testUnique(t, newDriver(t)) })
	t.Run("redelivers a job held past visibility timeout", func(t *testing.T) { testCrashRedelivery(t, newDriver(t)) })
	t.Run("never double-delivers across consumers", func(t *testing.T) { testNoDoubleDelivery(t, newDriver(t)) })
	t.Run("rejects invalid messages", func(t *testing.T) { testValidation(t, newDriver(t)) })
}

func qname(t *testing.T) string {
	return "ct-" + strings.NewReplacer("/", "-", " ", "_").Replace(t.Name()) + "-" + fmt.Sprint(time.Now().UnixNano())
}

func msg(q string, lane queue.Lane, payload string) queue.Message {
	return queue.Message{Queue: q, Lane: lane, Kind: "test", Payload: []byte(payload)}
}

func fastOpts(q string) queue.ConsumeOptions {
	return queue.ConsumeOptions{
		Queue:             q,
		Concurrency:       1,
		MaxAttempts:       3,
		VisibilityTimeout: 2 * time.Second,
		Backoff:           func(int) time.Duration { return 20 * time.Millisecond },
	}
}

type consumer struct {
	cancel context.CancelFunc
	done   chan struct{}
}

func (c consumer) stop() { c.cancel(); <-c.done }

// consume runs Consume in the background; the test's cleanup stops it.
func consume(t *testing.T, d queue.Driver, o queue.ConsumeOptions, h queue.Handler) consumer {
	ctx, cancel := context.WithCancel(context.Background())
	c := consumer{cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(c.done)
		if err := d.Consume(ctx, o, h); err != nil {
			t.Errorf("Consume: %v", err)
		}
	}()
	t.Cleanup(c.stop)
	return c
}

func eventually(t *testing.T, timeout time.Duration, cond func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out after %s waiting for: %s", timeout, what)
}

func enqueue(t *testing.T, d queue.Driver, m queue.Message) {
	t.Helper()
	if _, err := d.Enqueue(context.Background(), m); err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
}

func testAck(t *testing.T, d queue.Driver) {
	q := qname(t)
	enqueue(t, d, msg(q, queue.LaneBulk, "hello"))
	var calls atomic.Int32
	var got atomic.Value
	consume(t, d, fastOpts(q), func(_ context.Context, j queue.Job) error {
		calls.Add(1)
		got.Store(j)
		return nil
	})
	eventually(t, 2*time.Second, func() bool { return calls.Load() == 1 }, "first delivery")
	time.Sleep(300 * time.Millisecond)
	if n := calls.Load(); n != 1 {
		t.Fatalf("acked job delivered %d times", n)
	}
	j := got.Load().(queue.Job)
	if j.Attempt != 1 || string(j.Payload) != "hello" || j.Kind != "test" || j.Lane != queue.LaneBulk || j.ID == "" {
		t.Fatalf("unexpected job: %+v", j)
	}
}

func testRetry(t *testing.T, d queue.Driver) {
	q := qname(t)
	enqueue(t, d, msg(q, queue.LaneBulk, "x"))
	var attempts []int
	var mu sync.Mutex
	consume(t, d, fastOpts(q), func(_ context.Context, j queue.Job) error {
		mu.Lock()
		attempts = append(attempts, j.Attempt)
		mu.Unlock()
		if j.Attempt == 1 {
			return errors.New("temporary")
		}
		return nil
	})
	eventually(t, 2*time.Second, func() bool { mu.Lock(); defer mu.Unlock(); return len(attempts) == 2 }, "retry")
	time.Sleep(200 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	if len(attempts) != 2 || attempts[0] != 1 || attempts[1] != 2 {
		t.Fatalf("attempts = %v, want [1 2]", attempts)
	}
	dead, err := d.DeadLetters(context.Background(), q, 10)
	if err != nil || len(dead) != 0 {
		t.Fatalf("dead letters = %v, %v", dead, err)
	}
}

func testDeadLetter(t *testing.T, d queue.Driver) {
	q := qname(t)
	enqueue(t, d, msg(q, queue.LaneBulk, "doomed"))
	var calls atomic.Int32
	consume(t, d, fastOpts(q), func(context.Context, queue.Job) error {
		calls.Add(1)
		return errors.New("always fails")
	})
	var dead []queue.Job
	eventually(t, 3*time.Second, func() bool {
		dead, _ = d.DeadLetters(context.Background(), q, 10)
		return len(dead) == 1
	}, "job in dead-letter queue")
	time.Sleep(200 * time.Millisecond)
	if calls.Load() != 3 || dead[0].Attempt != 3 || string(dead[0].Payload) != "doomed" {
		t.Fatalf("calls = %d, dead = %+v", calls.Load(), dead[0])
	}
}

func testPermanent(t *testing.T, d queue.Driver) {
	q := qname(t)
	enqueue(t, d, msg(q, queue.LaneBulk, "bad"))
	var calls atomic.Int32
	consume(t, d, fastOpts(q), func(context.Context, queue.Job) error {
		calls.Add(1)
		return queue.Permanent(errors.New("invalid token"))
	})
	eventually(t, 2*time.Second, func() bool {
		dead, _ := d.DeadLetters(context.Background(), q, 10)
		return len(dead) == 1
	}, "permanent failure dead-lettered")
	time.Sleep(200 * time.Millisecond)
	if calls.Load() != 1 {
		t.Fatalf("permanent failure retried: %d calls", calls.Load())
	}
}

func testRetryAfter(t *testing.T, d queue.Driver) {
	q := qname(t)
	enqueue(t, d, msg(q, queue.LaneBulk, "x"))
	var mu sync.Mutex
	var seen []time.Time
	consume(t, d, fastOpts(q), func(_ context.Context, j queue.Job) error {
		mu.Lock()
		seen = append(seen, time.Now())
		mu.Unlock()
		if j.Attempt == 1 {
			return queue.RetryAfter(400 * time.Millisecond)
		}
		return nil
	})
	eventually(t, 3*time.Second, func() bool { mu.Lock(); defer mu.Unlock(); return len(seen) == 2 }, "second delivery")
	mu.Lock()
	defer mu.Unlock()
	if gap := seen[1].Sub(seen[0]); gap < 380*time.Millisecond {
		t.Fatalf("redelivered after %v, want >= 400ms", gap)
	}
}

func testDelay(t *testing.T, d queue.Driver) {
	q := qname(t)
	start := time.Now()
	m := msg(q, queue.LaneBulk, "later")
	m.Delay = 400 * time.Millisecond
	enqueue(t, d, m)
	var at atomic.Int64
	consume(t, d, fastOpts(q), func(context.Context, queue.Job) error {
		at.Store(time.Since(start).Milliseconds())
		return nil
	})
	eventually(t, 3*time.Second, func() bool { return at.Load() > 0 }, "delayed delivery")
	if at.Load() < 380 {
		t.Fatalf("delivered after %dms, want >= 400ms", at.Load())
	}
}

func testLanePriority(t *testing.T, d queue.Driver) {
	q := qname(t)
	for i := range 5 {
		enqueue(t, d, msg(q, queue.LaneBulk, fmt.Sprint("b", i)))
	}
	for i := range 5 {
		enqueue(t, d, msg(q, queue.LaneTransactional, fmt.Sprint("t", i)))
	}
	var mu sync.Mutex
	var order []queue.Lane
	consume(t, d, fastOpts(q), func(_ context.Context, j queue.Job) error {
		mu.Lock()
		order = append(order, j.Lane)
		mu.Unlock()
		return nil
	})
	eventually(t, 3*time.Second, func() bool { mu.Lock(); defer mu.Unlock(); return len(order) == 10 }, "all 10 jobs")
	mu.Lock()
	defer mu.Unlock()
	for i := range 5 {
		if order[i] != queue.LaneTransactional {
			t.Fatalf("delivery order %v: bulk served before all transactional jobs", order)
		}
	}
}

func testUnique(t *testing.T, d queue.Driver) {
	q := qname(t)
	m := msg(q, queue.LaneTransactional, "otp")
	m.UniqueKey = "user-42-otp"
	enqueue(t, d, m)
	if _, err := d.Enqueue(context.Background(), m); !errors.Is(err, queue.ErrDuplicate) {
		t.Fatalf("second enqueue err = %v, want ErrDuplicate", err)
	}
	var calls atomic.Int32
	consume(t, d, fastOpts(q), func(context.Context, queue.Job) error { calls.Add(1); return nil })
	eventually(t, 2*time.Second, func() bool { return calls.Load() == 1 }, "unique job processed")
	eventually(t, 2*time.Second, func() bool {
		_, err := d.Enqueue(context.Background(), m)
		return err == nil
	}, "unique key released after ack")
}

func testCrashRedelivery(t *testing.T, d queue.Driver) {
	q := qname(t)
	enqueue(t, d, msg(q, queue.LaneBulk, "stuck"))

	release := make(chan struct{})
	var seenByA atomic.Bool
	optsA := fastOpts(q)
	optsA.VisibilityTimeout = 300 * time.Millisecond
	a := consume(t, d, optsA, func(context.Context, queue.Job) error {
		seenByA.Store(true)
		<-release // simulates a hung or crashed worker: never reports a result in time
		return nil
	})
	t.Cleanup(func() { close(release) }) // runs before a.stop (cleanups are LIFO)
	eventually(t, 2*time.Second, seenByA.Load, "consumer A received the job")
	a.cancel()

	var gotB atomic.Value
	optsB := fastOpts(q)
	optsB.VisibilityTimeout = 300 * time.Millisecond
	consume(t, d, optsB, func(_ context.Context, j queue.Job) error { gotB.Store(j); return nil })
	eventually(t, 3*time.Second, func() bool { return gotB.Load() != nil }, "redelivery to consumer B")
	if j := gotB.Load().(queue.Job); j.Attempt != 2 {
		t.Fatalf("redelivered attempt = %d, want 2", j.Attempt)
	}
}

func testNoDoubleDelivery(t *testing.T, d queue.Driver) {
	q := qname(t)
	const n = 200
	for i := range n {
		enqueue(t, d, msg(q, queue.LaneBulk, fmt.Sprint(i)))
	}
	var mu sync.Mutex
	counts := map[string]int{}
	h := func(_ context.Context, j queue.Job) error {
		mu.Lock()
		counts[string(j.Payload)]++
		mu.Unlock()
		return nil
	}
	o := fastOpts(q)
	o.Concurrency = 8
	consume(t, d, o, h)
	consume(t, d, o, h)
	eventually(t, 5*time.Second, func() bool { mu.Lock(); defer mu.Unlock(); return len(counts) == n }, "all jobs delivered")
	time.Sleep(300 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	for p, c := range counts {
		if c != 1 {
			t.Fatalf("job %s delivered %d times", p, c)
		}
	}
}

func testValidation(t *testing.T, d queue.Driver) {
	for _, m := range []queue.Message{
		{Lane: queue.LaneBulk, Kind: "k"},
		{Queue: "q", Lane: "urgent", Kind: "k"},
	} {
		if _, err := d.Enqueue(context.Background(), m); err == nil {
			t.Errorf("invalid message accepted: %+v", m)
		}
	}
}
```

- [ ] **Step 6: Write the failing driver test**

`internal/queue/memqueue/memqueue_test.go`:

```go
package memqueue_test

import (
	"testing"

	"github.com/rezify-labs/rezify/internal/queue"
	"github.com/rezify-labs/rezify/internal/queue/memqueue"
	"github.com/rezify-labs/rezify/internal/queue/queuetest"
)

func TestContract(t *testing.T) {
	queuetest.Run(t, func(t *testing.T) queue.Driver {
		d := memqueue.New()
		t.Cleanup(func() { _ = d.Close() })
		return d
	})
}
```

Run: `go test ./internal/queue/memqueue/`
Expected: FAIL with `undefined: memqueue.New`.

- [ ] **Step 7: Write `internal/queue/memqueue/memqueue.go`**

```go
// Package memqueue is an in-process queue.Driver for tests and single-node development.
// It keeps everything in memory and loses all jobs on restart.
package memqueue

import (
	"bytes"
	"context"
	"errors"
	"strconv"
	"sync"
	"time"

	"github.com/rezify-labs/rezify/internal/queue"
)

var errClosed = errors.New("memqueue: driver is closed")

type entry struct {
	job     queue.Job
	unique  string
	readyAt time.Time
	seq     uint64
}

type held struct {
	e        entry
	deadline time.Time
}

type state struct {
	ready []entry // a linear scan is fine for a test-sized driver
	held  map[string]*held
	dead  []queue.Job
}

// Driver implements queue.Driver in memory.
type Driver struct {
	mu     sync.Mutex
	queues map[string]*state
	unique map[string]bool
	seq    uint64
	nextID uint64
	closed bool
}

// New returns an empty driver.
func New() *Driver {
	return &Driver{queues: map[string]*state{}, unique: map[string]bool{}}
}

func (d *Driver) state(q string) *state {
	s, ok := d.queues[q]
	if !ok {
		s = &state{held: map[string]*held{}}
		d.queues[q] = s
	}
	return s
}

func (d *Driver) push(q string, e entry) {
	d.seq++
	e.seq = d.seq
	s := d.state(q)
	s.ready = append(s.ready, e)
}

func uniqueKey(q, key string) string { return q + "\x00" + key }

// Enqueue implements queue.Driver.
func (d *Driver) Enqueue(_ context.Context, m queue.Message) (string, error) {
	if err := m.Validate(); err != nil {
		return "", err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return "", errClosed
	}
	if m.UniqueKey != "" {
		k := uniqueKey(m.Queue, m.UniqueKey)
		if d.unique[k] {
			return "", queue.ErrDuplicate
		}
		d.unique[k] = true
	}
	d.nextID++
	id := strconv.FormatUint(d.nextID, 10)
	d.push(m.Queue, entry{
		job:     queue.Job{ID: id, Queue: m.Queue, Lane: m.Lane, Kind: m.Kind, Payload: bytes.Clone(m.Payload)},
		unique:  m.UniqueKey,
		readyAt: time.Now().Add(m.Delay),
	})
	return id, nil
}

// take returns the next ready job: transactional before bulk, then oldest first.
func (d *Driver) take(q string, visibility time.Duration) (queue.Job, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	s := d.state(q)
	now := time.Now()
	for id, h := range s.held {
		if now.After(h.deadline) { // the consumer holding it is dead or stuck
			delete(s.held, id)
			h.e.readyAt = now
			d.push(q, h.e)
		}
	}
	best := -1
	for i, e := range s.ready {
		if e.readyAt.After(now) {
			continue
		}
		if best == -1 || before(e, s.ready[best]) {
			best = i
		}
	}
	if best == -1 {
		return queue.Job{}, false
	}
	e := s.ready[best]
	s.ready = append(s.ready[:best], s.ready[best+1:]...)
	e.job.Attempt++
	s.held[e.job.ID] = &held{e: e, deadline: now.Add(visibility)}
	return e.job, true
}

func before(a, b entry) bool {
	if a.job.Lane != b.job.Lane {
		return a.job.Lane == queue.LaneTransactional
	}
	return a.seq < b.seq
}

// settle records a handler result. A result for an attempt that was already
// redelivered is stale and ignored, so a hung worker cannot ack someone else's delivery.
func (d *Driver) settle(o queue.ConsumeOptions, job queue.Job, err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	s := d.state(o.Queue)
	h, ok := s.held[job.ID]
	if !ok || h.e.job.Attempt != job.Attempt {
		return
	}
	delete(s.held, job.ID)
	switch {
	case err == nil:
		delete(d.unique, uniqueKey(o.Queue, h.e.unique))
	case queue.IsPermanent(err) || job.Attempt >= o.MaxAttempts:
		s.dead = append(s.dead, h.e.job)
		delete(d.unique, uniqueKey(o.Queue, h.e.unique))
	default:
		delay, ok := queue.RetryDelay(err)
		if !ok {
			delay = o.Backoff(job.Attempt)
		}
		h.e.readyAt = time.Now().Add(delay)
		d.push(o.Queue, h.e)
	}
}

// Consume implements queue.Driver.
func (d *Driver) Consume(ctx context.Context, o queue.ConsumeOptions, h queue.Handler) error {
	o = o.Normalize()
	if o.Queue == "" {
		return errors.New("memqueue: ConsumeOptions.Queue is required")
	}
	slots := make(chan struct{}, o.Concurrency)
	var wg sync.WaitGroup
	defer wg.Wait()
	idle := time.NewTicker(5 * time.Millisecond)
	defer idle.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case slots <- struct{}{}:
		}
		job, ok := d.take(o.Queue, o.VisibilityTimeout)
		if !ok {
			<-slots
			select {
			case <-ctx.Done():
				return nil
			case <-idle.C:
			}
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-slots }()
			err := h(ctx, job)
			if err != nil && ctx.Err() != nil {
				return // shutting down: leave the job for redelivery
			}
			d.settle(o, job, err)
		}()
	}
}

// DeadLetters implements queue.Driver.
func (d *Driver) DeadLetters(_ context.Context, q string, limit int) ([]queue.Job, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	dead := d.state(q).dead
	if limit > 0 && len(dead) > limit {
		dead = dead[:limit]
	}
	out := make([]queue.Job, len(dead))
	copy(out, dead)
	return out, nil
}

// Close implements queue.Driver. Later Enqueue calls fail.
func (d *Driver) Close() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.closed = true
	return nil
}
```

- [ ] **Step 8: Run the contract suite with the race detector, three times**

Run: `go test -race -count=3 ./internal/queue/...`
Expected: PASS for all 11 contract subtests, every run.

- [ ] **Step 9: Prove the suite catches broken drivers**

Make each change below, run `go test ./internal/queue/memqueue/`, confirm the named subtest FAILS, then revert:

| Temporary break in memqueue.go | Subtest that must fail |
|---|---|
| In `before`, always `return a.seq < b.seq` | `serves transactional before bulk` |
| In `settle`, remove the `job.Attempt >= o.MaxAttempts` condition | `dead-letters after max attempts` |
| In `take`, delete the loop that requeues expired held jobs | `redelivers a job held past visibility timeout` |
| In `settle` (`err == nil` case), remove the `delete(d.unique, ...)` line | `rejects duplicate unique keys while pending` |

- [ ] **Step 10: Commit (owner OK first)**

```bash
git add internal/queue
git commit -m "feat: queue driver contract, contract suite and in-memory driver"
```

---

### Task 6: Fake provider core and fake FCM

**Files:**
- Create: `test/fakeproviders/core.go`, `test/fakeproviders/fcm.go`
- Test: `test/fakeproviders/fcm_test.go`

**Interfaces:**
- Produces: `fakeproviders.Behavior{Latency time.Duration; FailureRate float64; RatePerSec float64; Burst int}`; `(*Stats)` with `Accepted, Unregistered, Throttled, Failed, Rejected atomic.Int64`; `fakeproviders.NewFCM(project string, b Behavior) *FCM`; `(*FCM).Handler() http.Handler`; `(*FCM).MarkUnregistered(tokens ...string)`; `(*FCM).Stats() *Stats`; const `fakeproviders.FakeAccessToken`.

- [ ] **Step 1: Add the rate-limit dependency**

```bash
go get golang.org/x/time@latest
```

- [ ] **Step 2: Write the failing tests**

`test/fakeproviders/fcm_test.go`:

```go
package fakeproviders

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func postJSON(t *testing.T, url, auth, body string) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, url, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

func newFCMServer(t *testing.T, b Behavior) (*FCM, string) {
	f := NewFCM("demo", b)
	srv := httptest.NewServer(f.Handler())
	t.Cleanup(srv.Close)
	return f, srv.URL + "/v1/projects/demo/messages:send"
}

const bearer = "Bearer " + FakeAccessToken

func TestFCMAcceptsValidMessage(t *testing.T) {
	f, url := newFCMServer(t, Behavior{})
	resp, body := postJSON(t, url, bearer, `{"message":{"token":"tok-1","notification":{"title":"hi"}}}`)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, `"name":"projects/demo/messages/`) {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	if f.Stats().Accepted.Load() != 1 {
		t.Fatal("accepted counter not incremented")
	}
}

func TestFCMRequiresAuth(t *testing.T) {
	_, url := newFCMServer(t, Behavior{})
	resp, _ := postJSON(t, url, "", `{"message":{"token":"tok-1"}}`)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("code = %d", resp.StatusCode)
	}
}

func TestFCMUnregisteredToken(t *testing.T) {
	f, url := newFCMServer(t, Behavior{})
	f.MarkUnregistered("dead-token")
	resp, body := postJSON(t, url, bearer, `{"message":{"token":"dead-token"}}`)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("code = %d", resp.StatusCode)
	}
	var e struct {
		Error struct {
			Status  string `json:"status"`
			Details []struct {
				ErrorCode string `json:"errorCode"`
			} `json:"details"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(body), &e); err != nil {
		t.Fatal(err)
	}
	if e.Error.Status != "NOT_FOUND" || len(e.Error.Details) != 1 || e.Error.Details[0].ErrorCode != "UNREGISTERED" {
		t.Fatalf("error body = %s", body)
	}
}

func TestFCMRateLimit(t *testing.T) {
	f, url := newFCMServer(t, Behavior{RatePerSec: 1, Burst: 1})
	postJSON(t, url, bearer, `{"message":{"token":"a"}}`)
	resp, _ := postJSON(t, url, bearer, `{"message":{"token":"b"}}`)
	if resp.StatusCode != http.StatusTooManyRequests || resp.Header.Get("Retry-After") != "1" {
		t.Fatalf("code = %d retry-after = %q", resp.StatusCode, resp.Header.Get("Retry-After"))
	}
	if f.Stats().Throttled.Load() != 1 {
		t.Fatal("throttled counter not incremented")
	}
}

func TestFCMInjectedFailure(t *testing.T) {
	_, url := newFCMServer(t, Behavior{FailureRate: 1})
	resp, _ := postJSON(t, url, bearer, `{"message":{"token":"a"}}`)
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("code = %d", resp.StatusCode)
	}
}

func TestFCMRejectsMessageWithoutTarget(t *testing.T) {
	_, url := newFCMServer(t, Behavior{})
	resp, _ := postJSON(t, url, bearer, `{"message":{}}`)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("code = %d", resp.StatusCode)
	}
}

func TestFCMTokenEndpoint(t *testing.T) {
	f := NewFCM("demo", Behavior{})
	srv := httptest.NewServer(f.Handler())
	defer srv.Close()
	resp, body := postJSON(t, srv.URL+"/token", "", "")
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, FakeAccessToken) {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
}
```

- [ ] **Step 3: Run the tests to verify they fail**

Run: `go test ./test/fakeproviders/...`
Expected: FAIL with `undefined: NewFCM`.

- [ ] **Step 4: Write the implementation**

`test/fakeproviders/core.go`:

```go
// Package fakeproviders imitates FCM, APNs and Web Push for tests and load tests.
// Rezify's own tests never call real providers.
package fakeproviders

import (
	"context"
	"encoding/json"
	"math/rand/v2"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/time/rate"
)

// Behavior configures how a fake answers. The zero value is fast and always succeeds.
type Behavior struct {
	Latency     time.Duration // added to every request
	FailureRate float64       // 0..1 share of requests answered with 503
	RatePerSec  float64       // 0 = unlimited; above it the fake answers 429 with Retry-After: 1
	Burst       int           // token bucket size, default 1
}

// Stats counts answers by outcome. Load tests compare them with Rezify's own counts.
type Stats struct {
	Accepted     atomic.Int64
	Unregistered atomic.Int64
	Throttled    atomic.Int64
	Failed       atomic.Int64
	Rejected     atomic.Int64 // bad auth or bad request
}

type verdict int

const (
	pass verdict = iota
	throttle
	fail
)

type core struct {
	b       Behavior
	limiter *rate.Limiter
	mu      sync.RWMutex
	invalid map[string]bool
	stats   Stats
	nextID  atomic.Int64
}

func newCore(b Behavior) *core {
	c := &core{b: b, invalid: map[string]bool{}}
	if b.RatePerSec > 0 {
		c.limiter = rate.NewLimiter(rate.Limit(b.RatePerSec), max(b.Burst, 1))
	}
	return c
}

// MarkUnregistered makes the fake answer these device tokens as no longer valid.
func (c *core) MarkUnregistered(tokens ...string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, t := range tokens {
		c.invalid[t] = true
	}
}

// Stats returns the live counters.
func (c *core) Stats() *Stats { return &c.stats }

func (c *core) unregistered(token string) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.invalid[token]
}

// gate applies latency, then the rate limit, then random failures.
func (c *core) gate(ctx context.Context) verdict {
	if c.b.Latency > 0 {
		select {
		case <-time.After(c.b.Latency):
		case <-ctx.Done():
			return fail
		}
	}
	if c.limiter != nil && !c.limiter.Allow() {
		c.stats.Throttled.Add(1)
		return throttle
	}
	if c.b.FailureRate > 0 && rand.Float64() < c.b.FailureRate { //nolint:gosec // fault injection, not security
		c.stats.Failed.Add(1)
		return fail
	}
	return pass
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
```

`test/fakeproviders/fcm.go`:

```go
package fakeproviders

import (
	"encoding/json"
	"fmt"
	"net/http"
)

// FakeAccessToken is the OAuth token the fake FCM issues and expects.
const FakeAccessToken = "fake-fcm-access-token"

// FCM imitates the FCM HTTP v1 API and its OAuth token endpoint.
type FCM struct {
	*core
	project string
}

// NewFCM returns a fake for one Firebase project.
func NewFCM(project string, b Behavior) *FCM {
	return &FCM{core: newCore(b), project: project}
}

// Handler serves POST /token and POST /v1/projects/{project}/messages:send.
func (f *FCM) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"access_token": FakeAccessToken, "token_type": "Bearer", "expires_in": 3600,
		})
	})
	mux.HandleFunc("POST /v1/projects/{project}/messages:send", f.send)
	return mux
}

func (f *FCM) send(w http.ResponseWriter, r *http.Request) {
	if r.PathValue("project") != f.project {
		f.stats.Rejected.Add(1)
		fcmError(w, http.StatusNotFound, "NOT_FOUND", "", "project not found")
		return
	}
	if r.Header.Get("Authorization") != "Bearer "+FakeAccessToken {
		f.stats.Rejected.Add(1)
		fcmError(w, http.StatusUnauthorized, "UNAUTHENTICATED", "", "request had invalid authentication credentials")
		return
	}
	var body struct {
		Message struct {
			Token string `json:"token"`
			Topic string `json:"topic"`
		} `json:"message"`
	}
	err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&body)
	if err != nil || (body.Message.Token == "" && body.Message.Topic == "") {
		f.stats.Rejected.Add(1)
		fcmError(w, http.StatusBadRequest, "INVALID_ARGUMENT", "INVALID_ARGUMENT", "message needs a token or a topic")
		return
	}
	switch f.gate(r.Context()) {
	case throttle:
		w.Header().Set("Retry-After", "1")
		fcmError(w, http.StatusTooManyRequests, "RESOURCE_EXHAUSTED", "QUOTA_EXCEEDED", "quota exceeded")
		return
	case fail:
		fcmError(w, http.StatusServiceUnavailable, "UNAVAILABLE", "UNAVAILABLE", "the service is unavailable")
		return
	}
	if body.Message.Token != "" && f.unregistered(body.Message.Token) {
		f.stats.Unregistered.Add(1)
		fcmError(w, http.StatusNotFound, "NOT_FOUND", "UNREGISTERED", "Requested entity was not found.")
		return
	}
	f.stats.Accepted.Add(1)
	writeJSON(w, http.StatusOK, map[string]string{
		"name": fmt.Sprintf("projects/%s/messages/%d", f.project, f.nextID.Add(1)),
	})
}

// fcmError writes FCM's error shape, including the FcmError detail Rezify classifies on.
func fcmError(w http.ResponseWriter, code int, status, errorCode, message string) {
	e := map[string]any{"code": code, "message": message, "status": status}
	if errorCode != "" {
		e["details"] = []map[string]string{{
			"@type":     "type.googleapis.com/google.firebase.fcm.v1.FcmError",
			"errorCode": errorCode,
		}}
	}
	writeJSON(w, code, map[string]any{"error": e})
}
```

- [ ] **Step 5: Run the tests to verify they pass**

Run: `go test -race ./test/fakeproviders/...`
Expected: PASS (7 tests).

- [ ] **Step 6: Commit (owner OK first)**

```bash
git add go.mod go.sum test/fakeproviders
git commit -m "test: add fake provider core and fake FCM v1 server"
```

---

### Task 7: Fake APNs, fake Web Push and the `rezify-fakes` command

**Files:**
- Create: `test/fakeproviders/apns.go`, `test/fakeproviders/webpush.go`, `cmd/rezify-fakes/main.go`
- Test: `test/fakeproviders/apns_test.go`, `test/fakeproviders/webpush_test.go`

**Interfaces:**
- Consumes: `Behavior`, `core`, `writeJSON` from Task 6.
- Produces: `fakeproviders.NewAPNs(b Behavior) *APNs`, `fakeproviders.NewWebPush(b Behavior) *WebPush`, each with `Handler() http.Handler`, `MarkUnregistered`, `Stats`.

- [ ] **Step 1: Write the failing tests**

`test/fakeproviders/apns_test.go`:

```go
package fakeproviders

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

var validToken = strings.Repeat("ab", 32)

func newAPNsServer(t *testing.T, b Behavior) (*APNs, *httptest.Server) {
	a := NewAPNs(b)
	srv := httptest.NewUnstartedServer(a.Handler())
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return a, srv
}

func apnsPush(t *testing.T, srv *httptest.Server, token string, body []byte, auth bool) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, srv.URL+"/3/device/"+token, bytes.NewReader(body))
	req.Header.Set("apns-topic", "com.example.app")
	req.Header.Set("apns-push-type", "alert")
	if auth {
		req.Header.Set("authorization", "bearer fake.jwt.token")
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

func TestAPNsAcceptsOverHTTP2(t *testing.T) {
	a, srv := newAPNsServer(t, Behavior{})
	resp, _ := apnsPush(t, srv, validToken, []byte(`{"aps":{"alert":"hi"}}`), true)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("apns-id") == "" {
		t.Fatalf("code = %d apns-id = %q", resp.StatusCode, resp.Header.Get("apns-id"))
	}
	if resp.ProtoMajor != 2 {
		t.Fatalf("protocol = HTTP/%d, APNs requires HTTP/2", resp.ProtoMajor)
	}
	if a.Stats().Accepted.Load() != 1 {
		t.Fatal("accepted counter not incremented")
	}
}

func TestAPNsUnregistered(t *testing.T) {
	a, srv := newAPNsServer(t, Behavior{})
	a.MarkUnregistered(validToken)
	resp, body := apnsPush(t, srv, validToken, []byte(`{"aps":{}}`), true)
	if resp.StatusCode != http.StatusGone || !strings.Contains(body, `"reason":"Unregistered"`) {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
}

func TestAPNsErrors(t *testing.T) {
	_, srv := newAPNsServer(t, Behavior{})
	cases := []struct {
		name, token string
		body        []byte
		auth        bool
		code        int
		reason      string
	}{
		{"missing auth", validToken, []byte(`{}`), false, http.StatusForbidden, "MissingProviderToken"},
		{"bad token", "xyz", []byte(`{}`), true, http.StatusBadRequest, "BadDeviceToken"},
		{"empty payload", validToken, nil, true, http.StatusBadRequest, "PayloadEmpty"},
		{"too large", validToken, bytes.Repeat([]byte("a"), 4097), true, http.StatusRequestEntityTooLarge, "PayloadTooLarge"},
	}
	for _, c := range cases {
		resp, body := apnsPush(t, srv, c.token, c.body, c.auth)
		if resp.StatusCode != c.code || !strings.Contains(body, c.reason) {
			t.Errorf("%s: %d %s", c.name, resp.StatusCode, body)
		}
	}
}

func TestAPNsThrottle(t *testing.T) {
	_, srv := newAPNsServer(t, Behavior{RatePerSec: 1, Burst: 1})
	apnsPush(t, srv, validToken, []byte(`{}`), true)
	resp, body := apnsPush(t, srv, validToken, []byte(`{}`), true)
	if resp.StatusCode != http.StatusTooManyRequests || !strings.Contains(body, "TooManyRequests") {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
}
```

`test/fakeproviders/webpush_test.go`:

```go
package fakeproviders

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func webPush(t *testing.T, url string, body []byte, vapid bool) *http.Response {
	t.Helper()
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, url, bytes.NewReader(body))
	req.Header.Set("TTL", "60")
	req.Header.Set("Content-Encoding", "aes128gcm")
	if vapid {
		req.Header.Set("Authorization", "vapid t=fake.jwt, k=fakekey")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp
}

func TestWebPush(t *testing.T) {
	p := NewWebPush(Behavior{})
	srv := httptest.NewServer(p.Handler())
	defer srv.Close()
	p.MarkUnregistered("gone-sub")

	if r := webPush(t, srv.URL+"/push/sub-1", []byte("cipher"), true); r.StatusCode != http.StatusCreated || r.Header.Get("Location") == "" {
		t.Fatalf("valid push: %d", r.StatusCode)
	}
	if r := webPush(t, srv.URL+"/push/gone-sub", []byte("cipher"), true); r.StatusCode != http.StatusGone {
		t.Fatalf("expired subscription: %d", r.StatusCode)
	}
	if r := webPush(t, srv.URL+"/push/sub-1", []byte("cipher"), false); r.StatusCode != http.StatusUnauthorized {
		t.Fatalf("missing VAPID: %d", r.StatusCode)
	}
	if r := webPush(t, srv.URL+"/push/sub-1", bytes.Repeat([]byte("a"), 4097), true); r.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized: %d", r.StatusCode)
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test ./test/fakeproviders/...`
Expected: FAIL with `undefined: NewAPNs`, `undefined: NewWebPush`.

- [ ] **Step 3: Write the implementation**

`test/fakeproviders/apns.go`:

```go
package fakeproviders

import (
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// apnsMaxPayload is Apple's limit for regular (non-VoIP) notifications.
const apnsMaxPayload = 4096

// APNs imitates Apple's provider API (POST /3/device/{token}). Serve it with TLS and
// HTTP/2 enabled, as Apple does: httptest.NewUnstartedServer, EnableHTTP2, StartTLS.
type APNs struct{ *core }

// NewAPNs returns a fake APNs.
func NewAPNs(b Behavior) *APNs { return &APNs{core: newCore(b)} }

// Handler serves POST /3/device/{token}.
func (a *APNs) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /3/device/{token}", a.push)
	return mux
}

func (a *APNs) push(w http.ResponseWriter, r *http.Request) {
	if !strings.HasPrefix(strings.ToLower(r.Header.Get("Authorization")), "bearer ") {
		a.reject(w, http.StatusForbidden, "MissingProviderToken")
		return
	}
	if r.Header.Get("apns-topic") == "" {
		a.reject(w, http.StatusBadRequest, "MissingTopic")
		return
	}
	token := r.PathValue("token")
	if _, err := hex.DecodeString(token); err != nil || len(token) != 64 {
		a.reject(w, http.StatusBadRequest, "BadDeviceToken")
		return
	}
	body, _ := io.ReadAll(io.LimitReader(r.Body, apnsMaxPayload+1))
	switch {
	case len(body) == 0:
		a.reject(w, http.StatusBadRequest, "PayloadEmpty")
		return
	case len(body) > apnsMaxPayload:
		a.reject(w, http.StatusRequestEntityTooLarge, "PayloadTooLarge")
		return
	}
	switch a.gate(r.Context()) {
	case throttle:
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"reason": "TooManyRequests"})
		return
	case fail:
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"reason": "ServiceUnavailable"})
		return
	}
	if a.unregistered(token) {
		a.stats.Unregistered.Add(1)
		writeJSON(w, http.StatusGone, map[string]any{"reason": "Unregistered", "timestamp": time.Now().UnixMilli()})
		return
	}
	a.stats.Accepted.Add(1)
	w.Header().Set("apns-id", fmt.Sprintf("00000000-0000-4000-8000-%012d", a.nextID.Add(1)))
	w.WriteHeader(http.StatusOK)
}

func (a *APNs) reject(w http.ResponseWriter, code int, reason string) {
	a.stats.Rejected.Add(1)
	writeJSON(w, code, map[string]string{"reason": reason})
}
```

`test/fakeproviders/webpush.go`:

```go
package fakeproviders

import (
	"fmt"
	"io"
	"net/http"
	"strings"
)

// webPushMaxPayload is the encrypted record size push services accept.
const webPushMaxPayload = 4096

// WebPush imitates a browser push service endpoint (RFC 8030) with VAPID (RFC 8292).
type WebPush struct{ *core }

// NewWebPush returns a fake push service.
func NewWebPush(b Behavior) *WebPush { return &WebPush{core: newCore(b)} }

// Handler serves POST /push/{subscription}.
func (p *WebPush) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /push/{subscription}", p.push)
	return mux
}

func (p *WebPush) push(w http.ResponseWriter, r *http.Request) {
	if !strings.HasPrefix(r.Header.Get("Authorization"), "vapid ") {
		p.stats.Rejected.Add(1)
		http.Error(w, "missing VAPID authorization", http.StatusUnauthorized)
		return
	}
	if r.Header.Get("TTL") == "" {
		p.stats.Rejected.Add(1)
		http.Error(w, "missing TTL header", http.StatusBadRequest)
		return
	}
	body, _ := io.ReadAll(io.LimitReader(r.Body, webPushMaxPayload+1))
	if len(body) > webPushMaxPayload {
		p.stats.Rejected.Add(1)
		http.Error(w, "payload too large", http.StatusRequestEntityTooLarge)
		return
	}
	if len(body) > 0 && r.Header.Get("Content-Encoding") != "aes128gcm" {
		p.stats.Rejected.Add(1)
		http.Error(w, "payload must use aes128gcm", http.StatusBadRequest)
		return
	}
	switch p.gate(r.Context()) {
	case throttle:
		w.Header().Set("Retry-After", "1")
		http.Error(w, "too many requests", http.StatusTooManyRequests)
		return
	case fail:
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
		return
	}
	if p.unregistered(r.PathValue("subscription")) {
		p.stats.Unregistered.Add(1)
		http.Error(w, "subscription expired", http.StatusGone)
		return
	}
	p.stats.Accepted.Add(1)
	w.Header().Set("Location", fmt.Sprintf("/messages/%d", p.nextID.Add(1)))
	w.WriteHeader(http.StatusCreated)
}
```

`cmd/rezify-fakes/main.go`:

```go
// Command rezify-fakes runs fake FCM, APNs and Web Push servers for local and load tests.
// Never point a production Rezify at it.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/rezify-labs/rezify/test/fakeproviders"
)

func main() {
	fcmAddr := flag.String("fcm-addr", "127.0.0.1:9001", "fake FCM listen address (HTTP)")
	apnsAddr := flag.String("apns-addr", "127.0.0.1:9002", "fake APNs listen address (HTTPS, HTTP/2, self-signed)")
	wpAddr := flag.String("webpush-addr", "127.0.0.1:9003", "fake Web Push listen address (HTTP)")
	project := flag.String("fcm-project", "rezify-load", "Firebase project id the fake FCM accepts")
	latency := flag.Duration("latency", 0, "latency added to every request")
	failRate := flag.Float64("failure-rate", 0, "share of requests answered with 503 (0..1)")
	rps := flag.Float64("rate", 0, "requests per second before 429 (0 = unlimited)")
	burst := flag.Int("burst", 100, "rate limit burst")
	flag.Parse()

	b := fakeproviders.Behavior{Latency: *latency, FailureRate: *failRate, RatePerSec: *rps, Burst: *burst}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	plain := func(addr string, h http.Handler) *http.Server {
		s := &http.Server{Addr: addr, Handler: h, ReadHeaderTimeout: 5 * time.Second}
		go func() {
			if err := s.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				fmt.Fprintln(os.Stderr, "rezify-fakes:", err)
				os.Exit(1)
			}
		}()
		return s
	}
	fcm := plain(*fcmAddr, fakeproviders.NewFCM(*project, b).Handler())
	wp := plain(*wpAddr, fakeproviders.NewWebPush(b).Handler())

	// APNs needs TLS + HTTP/2; httptest's built-in self-signed certificate is enough for a fake.
	ln, err := net.Listen("tcp", *apnsAddr)
	if err != nil {
		fmt.Fprintln(os.Stderr, "rezify-fakes:", err)
		os.Exit(1)
	}
	apns := httptest.NewUnstartedServer(fakeproviders.NewAPNs(b).Handler())
	apns.Listener.Close()
	apns.Listener = ln
	apns.EnableHTTP2 = true
	apns.StartTLS()

	fmt.Printf("fake FCM      http://%s (project %q, token endpoint /token)\n", *fcmAddr, *project)
	fmt.Printf("fake APNs     %s (self-signed TLS, HTTP/2)\n", apns.URL)
	fmt.Printf("fake WebPush  http://%s/push/{subscription}\n", *wpAddr)

	<-ctx.Done()
	sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = fcm.Shutdown(sctx)
	_ = wp.Shutdown(sctx)
	apns.Close()
}
```

- [ ] **Step 4: Run the tests and a smoke check**

```bash
go test -race ./test/fakeproviders/...
go run ./cmd/rezify-fakes &
sleep 2
curl -s -XPOST localhost:9001/v1/projects/rezify-load/messages:send \
  -H 'Authorization: Bearer fake-fcm-access-token' -d '{"message":{"token":"t"}}'
# expect {"name":"projects/rezify-load/messages/1"}
kill %1
```

Expected: tests PASS; curl prints the message name.

- [ ] **Step 5: Commit (owner OK first)**

```bash
git add test/fakeproviders cmd/rezify-fakes
git commit -m "test: add fake APNs and Web Push servers and rezify-fakes command"
```

---

### Task 8: Makefile, linting and CI

**Files:**
- Create: `Makefile`, `.golangci.yml`, `.github/workflows/ci.yml`, `.github/dependabot.yml`
- Modify: `docs/specs/2026-11-25-rezify-core-design.md` (section 9.10: Dependabot instead of Renovate)

**Interfaces:**
- Consumes: every package above. `REDOCLY_VERSION` recorded in Task 4.
- Produces: `make check` = the same gates CI runs.

- [ ] **Step 1: Install pinned tools**

```bash
GOLANGCI_VERSION=$(gh release view -R golangci/golangci-lint --json tagName -q .tagName) && echo "$GOLANGCI_VERSION"
curl -sSfL https://raw.githubusercontent.com/golangci/golangci-lint/HEAD/install.sh | sh -s -- -b "$(go env GOPATH)/bin" "$GOLANGCI_VERSION"
GOVULN_VERSION=$(go list -m -versions golang.org/x/vuln | tr ' ' '\n' | tail -1) && echo "$GOVULN_VERSION"
go install "golang.org/x/vuln/cmd/govulncheck@${GOVULN_VERSION}"
```

Record `GOLANGCI_VERSION`, `GOVULN_VERSION` and `REDOCLY_VERSION` in the Makefile and CI below.

- [ ] **Step 2: Write `.golangci.yml`**

```yaml
version: "2"
linters:
  default: standard
  enable:
    - bodyclose
    - errorlint
    - gosec
    - misspell
    - noctx
    - unconvert
  exclusions:
    rules:
      - path: _test\.go
        linters: [gosec, noctx]
formatters:
  enable:
    - gofmt
    - goimports
  settings:
    goimports:
      local-prefixes:
        - github.com/rezify-labs/rezify
```

- [ ] **Step 3: Write the `Makefile`** (recipe lines start with a tab)

```makefile
GO              ?= go
PKG             := github.com/rezify-labs/rezify
VERSION         ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT          := $(shell git rev-parse --short HEAD 2>/dev/null || echo none)
DATE            := $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
LDFLAGS         := -s -w -X $(PKG)/internal/buildinfo.Version=$(VERSION) -X $(PKG)/internal/buildinfo.Commit=$(COMMIT) -X $(PKG)/internal/buildinfo.Date=$(DATE)
REDOCLY_VERSION := <value recorded in Task 4 Step 4>

.PHONY: build test lint vuln spec-lint tidy-check fakes check

build:
	$(GO) build -trimpath -ldflags "$(LDFLAGS)" -o bin/rezify ./cmd/rezify

test:
	$(GO) test -race -count=1 ./...

lint:
	golangci-lint run

vuln:
	govulncheck ./...

spec-lint:
	npx --yes @redocly/cli@$(REDOCLY_VERSION) lint --config openapi/redocly.yaml openapi/rezify.yaml

tidy-check:
	$(GO) mod tidy && git diff --exit-code go.mod go.sum

fakes:
	$(GO) run ./cmd/rezify-fakes

check: tidy-check lint vuln test spec-lint
```

Replace `<value recorded in Task 4 Step 4>` with the exact version string before saving (for example `2.11.1`). This is a value from an earlier step, not an open decision.

- [ ] **Step 4: Run all gates locally and fix every finding**

Run: `make check && make build && ./bin/rezify version`
Expected: every target exits 0; the binary prints a git-derived version. If `noctx` flags `net.Listen` or `ListenAndServe`, switch to `(&net.ListenConfig{}).Listen(ctx, "tcp", addr)` rather than silencing the linter.

- [ ] **Step 5: Look up action SHAs**

```bash
for a in actions/checkout actions/setup-go actions/setup-node golangci/golangci-lint-action actions/dependency-review-action; do
  tag=$(gh release view -R "$a" --json tagName -q .tagName)
  sha=$(gh api "repos/$a/commits/$tag" -q .sha)
  echo "$a@$sha # $tag"
done
```

Use these exact `owner/repo@sha # tag` strings in the workflow below.

- [ ] **Step 6: Write `.github/workflows/ci.yml`**

Every `uses:` line takes its `@<sha> # <tag>` value from Step 5.

```yaml
name: ci
on:
  push:
    branches: [main]
  pull_request:
permissions:
  contents: read
concurrency:
  group: ci-${{ github.ref }}
  cancel-in-progress: true
jobs:
  test:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@SHA_FROM_STEP_5 # tag
        with:
          persist-credentials: false
      - uses: actions/setup-go@SHA_FROM_STEP_5 # tag
        with:
          go-version-file: go.mod
      - name: go mod tidy is clean
        run: go mod tidy && git diff --exit-code go.mod go.sum
      - run: go test -race -count=1 ./...
  lint:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@SHA_FROM_STEP_5 # tag
        with:
          persist-credentials: false
      - uses: actions/setup-go@SHA_FROM_STEP_5 # tag
        with:
          go-version-file: go.mod
      - uses: golangci/golangci-lint-action@SHA_FROM_STEP_5 # tag
        with:
          version: GOLANGCI_VERSION_FROM_STEP_1
  vuln:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@SHA_FROM_STEP_5 # tag
        with:
          persist-credentials: false
      - uses: actions/setup-go@SHA_FROM_STEP_5 # tag
        with:
          go-version-file: go.mod
      - run: go run golang.org/x/vuln/cmd/govulncheck@GOVULN_VERSION_FROM_STEP_1 ./...
  openapi:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@SHA_FROM_STEP_5 # tag
        with:
          persist-credentials: false
      - uses: actions/setup-node@SHA_FROM_STEP_5 # tag
        with:
          node-version: "22"
      - run: npx --yes @redocly/cli@REDOCLY_VERSION_FROM_TASK_4 lint --config openapi/redocly.yaml openapi/rezify.yaml
  dependency-review:
    if: github.event_name == 'pull_request'
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@SHA_FROM_STEP_5 # tag
        with:
          persist-credentials: false
      - uses: actions/dependency-review-action@SHA_FROM_STEP_5 # tag
        with:
          fail-on-severity: moderate
```

The `SHA_FROM_STEP_5`, `GOLANGCI_VERSION_FROM_STEP_1`, `GOVULN_VERSION_FROM_STEP_1` and `REDOCLY_VERSION_FROM_TASK_4` markers are filled with the exact values printed by those steps before the file is saved. No marker may remain in the committed file: `grep -n '_FROM_' .github/workflows/ci.yml` must print nothing.

- [ ] **Step 7: Write `.github/dependabot.yml`**

```yaml
version: 2
updates:
  - package-ecosystem: gomod
    directory: /
    schedule:
      interval: weekly
    groups:
      go-deps:
        patterns: ["*"]
  - package-ecosystem: github-actions
    directory: /
    schedule:
      interval: weekly
    groups:
      actions:
        patterns: ["*"]
```

- [ ] **Step 8: Lint the workflows**

```bash
ACTIONLINT_VERSION=$(gh release view -R rhysd/actionlint --json tagName -q .tagName)
go run "github.com/rhysd/actionlint/cmd/actionlint@${ACTIONLINT_VERSION}"
grep -n '_FROM_' .github/workflows/*.yml || echo "no unfilled markers"
```

Expected: actionlint prints nothing; the grep prints `no unfilled markers`.

- [ ] **Step 9: Update the spec**

In section 9.10 of the spec, replace "Renovate keeps dependencies current." with "Dependabot keeps Go modules and GitHub Actions current (built into GitHub, no app to install)."

- [ ] **Step 10: Commit (owner OK first)**

```bash
git add Makefile .golangci.yml .github/workflows/ci.yml .github/dependabot.yml docs/specs
git commit -m "ci: add lint, test, vuln, openapi and dependency review gates"
```

---

### Task 9: Signed releases and container image

**Files:**
- Create: `.goreleaser.yaml`, `Dockerfile`, `.github/workflows/release.yml`

**Interfaces:**
- Consumes: `cmd/rezify`, `buildinfo` ldflags paths.
- Produces: on tag `v*`, archives for linux/darwin/windows × amd64/arm64, `checksums.txt` signed with cosign (keyless), an SPDX SBOM per archive, and a signed multi-arch image `ghcr.io/rezify-labs/rezify:<version>`.

- [ ] **Step 1: Install GoReleaser and pin the base image**

```bash
GORELEASER_VERSION=$(gh release view -R goreleaser/goreleaser --json tagName -q .tagName) && echo "$GORELEASER_VERSION"
go install "github.com/goreleaser/goreleaser/v2@${GORELEASER_VERSION}"
docker buildx imagetools inspect gcr.io/distroless/static-debian12:nonroot --format '{{json .Manifest.Digest}}'
```

Record the digest for the Dockerfile and the action SHAs (same lookup as Task 8 Step 5) for: `actions/checkout`, `actions/setup-go`, `sigstore/cosign-installer`, `anchore/sbom-action`, `docker/setup-qemu-action`, `docker/setup-buildx-action`, `docker/login-action`, `goreleaser/goreleaser-action`.

- [ ] **Step 2: Write the `Dockerfile`**

```dockerfile
# Release runtime image. GoReleaser copies the prebuilt static binary in.
FROM gcr.io/distroless/static-debian12:nonroot@sha256:DIGEST_FROM_STEP_1
COPY rezify /usr/bin/rezify
USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["/usr/bin/rezify"]
CMD ["serve", "--roles", "all"]
```

- [ ] **Step 3: Write `.goreleaser.yaml`**

```yaml
version: 2
project_name: rezify
before:
  hooks:
    - go mod tidy
builds:
  - id: rezify
    main: ./cmd/rezify
    binary: rezify
    env: [CGO_ENABLED=0]
    flags: [-trimpath]
    ldflags:
      - -s -w
      - -X github.com/rezify-labs/rezify/internal/buildinfo.Version={{ .Version }}
      - -X github.com/rezify-labs/rezify/internal/buildinfo.Commit={{ .ShortCommit }}
      - -X github.com/rezify-labs/rezify/internal/buildinfo.Date={{ .Date }}
    goos: [linux, darwin, windows]
    goarch: [amd64, arm64]
archives:
  - formats: [tar.gz]
    format_overrides:
      - goos: windows
        formats: [zip]
    files: [LICENSE, README.md]
checksum:
  name_template: checksums.txt
sboms:
  - artifacts: archive
signs:
  - cmd: cosign
    artifacts: checksum
    certificate: "${artifact}.pem"
    signature: "${artifact}.sig"
    args: ["sign-blob", "--output-certificate=${certificate}", "--output-signature=${signature}", "${artifact}", "--yes"]
dockers:
  - image_templates: ["ghcr.io/rezify-labs/rezify:{{ .Version }}-amd64"]
    use: buildx
    goarch: amd64
    dockerfile: Dockerfile
    build_flag_templates:
      - --platform=linux/amd64
      - --label=org.opencontainers.image.source=https://github.com/rezify-labs/rezify
      - --label=org.opencontainers.image.version={{ .Version }}
      - --label=org.opencontainers.image.licenses=AGPL-3.0-only
  - image_templates: ["ghcr.io/rezify-labs/rezify:{{ .Version }}-arm64"]
    use: buildx
    goarch: arm64
    dockerfile: Dockerfile
    build_flag_templates:
      - --platform=linux/arm64
      - --label=org.opencontainers.image.source=https://github.com/rezify-labs/rezify
      - --label=org.opencontainers.image.version={{ .Version }}
      - --label=org.opencontainers.image.licenses=AGPL-3.0-only
docker_manifests:
  - name_template: ghcr.io/rezify-labs/rezify:{{ .Version }}
    image_templates:
      - ghcr.io/rezify-labs/rezify:{{ .Version }}-amd64
      - ghcr.io/rezify-labs/rezify:{{ .Version }}-arm64
docker_signs:
  - cmd: cosign
    artifacts: manifests
    args: ["sign", "${artifact}@${digest}", "--yes"]
release:
  draft: true
```

`draft: true` keeps every release a draft until the owner publishes it by hand.

- [ ] **Step 4: Validate and build a local snapshot**

```bash
goreleaser check
goreleaser release --snapshot --clean --skip=sign,sbom,publish
IMG="ghcr.io/rezify-labs/rezify:$(jq -r .version dist/metadata.json)-amd64"
docker run --rm "$IMG" version
docker inspect --format '{{.Config.User}}' "$IMG"   # expect 65532:65532
```

Expected: `goreleaser check` passes. If it reports a deprecated key (for example a newer form of `dockers`), switch to the form it names and re-run. The image prints the snapshot version and runs as UID 65532.

- [ ] **Step 5: Write `.github/workflows/release.yml`**

```yaml
name: release
on:
  push:
    tags: ["v*"]
permissions:
  contents: write   # create the draft release
  packages: write   # push to ghcr.io
  id-token: write   # cosign keyless signing through GitHub OIDC
jobs:
  goreleaser:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@SHA # tag
        with:
          fetch-depth: 0
          persist-credentials: false
      - uses: actions/setup-go@SHA # tag
        with:
          go-version-file: go.mod
      - uses: sigstore/cosign-installer@SHA # tag
      - uses: anchore/sbom-action/download-syft@SHA # tag
      - uses: docker/setup-qemu-action@SHA # tag
      - uses: docker/setup-buildx-action@SHA # tag
      - uses: docker/login-action@SHA # tag
        with:
          registry: ghcr.io
          username: ${{ github.actor }}
          password: ${{ secrets.GITHUB_TOKEN }}
      - uses: goreleaser/goreleaser-action@SHA # tag
        with:
          distribution: goreleaser
          version: GORELEASER_VERSION_FROM_STEP_1
          args: release --clean
        env:
          GITHUB_TOKEN: ${{ secrets.GITHUB_TOKEN }}
```

Fill every `SHA # tag` and `GORELEASER_VERSION_FROM_STEP_1` from Step 1, then run Task 8 Step 8 again (actionlint and the marker grep must be clean).

- [ ] **Step 6: Commit (owner OK first)**

```bash
git add .goreleaser.yaml Dockerfile .github/workflows/release.yml
git commit -m "build: signed multi-arch releases with SBOM and distroless image"
```

The first real tag (`v0.1.0-alpha.1`) is pushed only when the owner decides, not in this phase.

---

### Task 10: Community files and CLA

**Files:**
- Create: `README.md`, `CONTRIBUTING.md`, `CODE_OF_CONDUCT.md`, `SECURITY.md`, `CLA.md`, `.github/CODEOWNERS`, `.github/PULL_REQUEST_TEMPLATE.md`, `.github/ISSUE_TEMPLATE/bug_report.yml`, `.github/ISSUE_TEMPLATE/feature_request.yml`, `.github/ISSUE_TEMPLATE/config.yml`, `.github/workflows/cla.yml`

**Interfaces:**
- Consumes: the owner's contact email and CLA approval (Owner inputs 2 and 3).

- [ ] **Step 1: Get the owner's GitHub login**

```bash
OWNER=$(gh api user -q .login) && echo "$OWNER"
```

- [ ] **Step 2: Write `README.md`**

```markdown
<p align="center"><img src="brand/rezify-avatar-1024.png" width="120" alt="Rezify logo"></p>

<h1 align="center">Rezify</h1>
<p align="center">Open source notification infrastructure. Push, in-app, email, SMS and chat from one self-hosted service.</p>

> **Status: pre-alpha.** Phase 0 (foundation) is in progress. Nothing here is ready for production yet.

## What Rezify will do

- Send push notifications through FCM, APNs, Web Push, Huawei and other OEM channels from one API.
- Serve many apps and many backend services from one install, each app with development and production environments.
- Let teams configure everything from a web dashboard: credentials, templates, segments, workflows.
- Scale out by role (`api`, `planner`, `worker`, `scheduler`, `realtime`) on PostgreSQL and Redis.

Read the [core design](docs/specs/2026-11-25-rezify-core-design.md) for the full picture.

## Build from source

Requires Go 1.26 or newer.

```bash
git clone https://github.com/rezify-labs/rezify.git
cd rezify
make build
REZIFY_QUEUE_DRIVER=memory ./bin/rezify serve --roles api
curl localhost:8080/healthz
```

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md). Report security issues privately, as described in [SECURITY.md](SECURITY.md).

## License

The Rezify server is licensed under [AGPL-3.0](LICENSE). Client and server SDKs are licensed under Apache-2.0.
```

- [ ] **Step 3: Write `CONTRIBUTING.md`**

```markdown
# Contributing to Rezify

Thank you for helping. This guide covers setup, the checks your change must pass and how a PR gets merged.

## Setup

- Go 1.26 or newer, Docker (for integration tests), Node.js 22 (for the OpenAPI lint).
- `make check` runs every gate CI runs: tidy check, lint, vulnerability scan, tests with the race detector, OpenAPI lint.

## How we work

1. Open an issue first for anything bigger than a small fix, so the design can be agreed before you write code.
2. Write the test first. Every bug fix comes with a test that fails without the fix.
3. Keep PRs focused. One concern per PR.
4. Commit messages follow [Conventional Commits](https://www.conventionalcommits.org/): `feat:`, `fix:`, `docs:`, `test:`, `ci:`, `build:`, `chore:`.

## Rules the code follows

- Queries are set-based and bounded: keyset pagination, bulk writes, no N+1.
- Secrets never appear in logs, errors, metrics or API responses. Error messages do not reveal whether an id exists.
- Every route is declared in `openapi/rezify.yaml`; a test fails if the router and the contract differ.
- Every queue driver passes `internal/queue/queuetest`. Every provider passes its contract suite against the fakes in `test/fakeproviders`.
- Comments explain why, not what.

## Contributor License Agreement

Before your first PR can be merged, sign the [CLA](CLA.md) by commenting on the PR as the CLA bot asks. You keep the copyright to your contribution; the CLA lets the project ship it under its licenses.
```

- [ ] **Step 4: Fetch the Code of Conduct verbatim**

```bash
curl -sSfL https://www.contributor-covenant.org/version/2/1/code_of_conduct/code_of_conduct.md -o CODE_OF_CONDUCT.md
grep -n 'INSERT CONTACT METHOD' CODE_OF_CONDUCT.md
```

Replace `[INSERT CONTACT METHOD]` with the owner's contact email (Owner input 2). Change nothing else in the file.

- [ ] **Step 5: Write `SECURITY.md`** (use the owner's contact email from Owner input 2 where shown)

```markdown
# Security Policy

## Reporting a vulnerability

Please do not open a public issue for security problems.

Report privately through GitHub: **Security → Report a vulnerability** on this repository. If you cannot use GitHub, email the address given by the project owner in this file.

Include the affected version or commit, steps to reproduce, and the impact you expect.

## What happens next

- We acknowledge the report within 3 working days.
- We confirm or reject it and share a fix plan within 14 days.
- We publish a fix and a GitHub Security Advisory, crediting you unless you ask us not to.
- We ask you to keep the issue private for up to 90 days, or until a fix is released, whichever comes first.

## Supported versions

Rezify is pre-alpha. Only the latest commit on `main` receives security fixes until v1.0.
```

Replace "the address given by the project owner in this file" with the actual email before committing.

- [ ] **Step 6: Prepare the CLA (owner approval gate)**

Proposed source: the Apache Software Foundation Individual Contributor License Agreement v2.2 (`https://www.apache.org/licenses/icla.pdf`), adapted so that "the Foundation" is replaced by the project owner, and the ASF-specific submission instructions are removed. Write the adapted text to `CLA.md`, show it to the owner, and **do not commit it until the owner approves the wording**. This is a legal document; the owner may want a lawyer to read it.

- [ ] **Step 7: Check the CLA action and write `.github/workflows/cla.yml`**

```bash
gh release view -R contributor-assistant/github-action --json tagName,publishedAt
```

If the latest release is older than 18 months, stop and ask the owner whether to use the hosted CLA Assistant (cla-assistant.io) instead. Otherwise look up its SHA as in Task 8 Step 5 and write:

```yaml
name: cla
on:
  issue_comment:
    types: [created]
  pull_request_target:
    types: [opened, closed, synchronize]
# pull_request_target runs with write access but this job never checks out PR code.
permissions:
  actions: write
  contents: write
  pull-requests: write
  statuses: write
jobs:
  cla:
    runs-on: ubuntu-latest
    if: github.event_name == 'pull_request_target' || github.event.comment.body == 'recheck' || github.event.comment.body == 'I have read the CLA Document and I hereby sign the CLA'
    steps:
      - uses: contributor-assistant/github-action@SHA # tag
        env:
          GITHUB_TOKEN: ${{ secrets.GITHUB_TOKEN }}
        with:
          path-to-signatures: signatures/cla.json
          path-to-document: https://github.com/rezify-labs/rezify/blob/main/CLA.md
          branch: cla-signatures
          allowlist: OWNER_LOGIN_FROM_STEP_1,dependabot[bot]
```

Fill `SHA # tag` and `OWNER_LOGIN_FROM_STEP_1`.

- [ ] **Step 8: Write the GitHub templates**

`.github/CODEOWNERS` (with the login from Step 1):

```
* @OWNER_LOGIN_FROM_STEP_1
```

`.github/PULL_REQUEST_TEMPLATE.md`:

```markdown
## What and why

<!-- What does this change, and what problem does it solve? Link the issue. -->

## How it was tested

- [ ] Tests added or updated (a bug fix includes a test that fails without the fix)
- [ ] `make check` passes locally

## Checklist

- [ ] New or changed routes are in `openapi/rezify.yaml`
- [ ] No secrets, tokens or ids in logs, errors or responses
- [ ] Docs updated if behaviour changed
```

`.github/ISSUE_TEMPLATE/config.yml`:

```yaml
blank_issues_enabled: false
contact_links:
  - name: Report a security vulnerability
    url: https://github.com/rezify-labs/rezify/security/advisories/new
    about: Please report security problems privately, not as a public issue.
```

`.github/ISSUE_TEMPLATE/bug_report.yml`:

```yaml
name: Bug report
description: Something does not work as documented.
labels: [bug]
body:
  - type: textarea
    id: what
    attributes:
      label: What happened
      description: What you did, what you expected, and what happened instead.
    validations:
      required: true
  - type: textarea
    id: repro
    attributes:
      label: Steps to reproduce
    validations:
      required: true
  - type: input
    id: version
    attributes:
      label: Rezify version
      description: Output of `rezify version`.
    validations:
      required: true
  - type: textarea
    id: logs
    attributes:
      label: Logs
      description: Remove tokens, keys and personal data before pasting.
      render: text
```

`.github/ISSUE_TEMPLATE/feature_request.yml`:

```yaml
name: Feature request
description: Suggest a new capability or channel.
labels: [enhancement]
body:
  - type: textarea
    id: problem
    attributes:
      label: Problem
      description: What are you trying to do, and what stops you today?
    validations:
      required: true
  - type: textarea
    id: proposal
    attributes:
      label: Proposed solution
  - type: textarea
    id: alternatives
    attributes:
      label: Alternatives considered
```

- [ ] **Step 9: Check the files**

```bash
grep -rn '_FROM_STEP\|INSERT CONTACT\|given by the project owner' README.md CONTRIBUTING.md CODE_OF_CONDUCT.md SECURITY.md .github || echo "all filled"
go run "github.com/rhysd/actionlint/cmd/actionlint@${ACTIONLINT_VERSION}"
```

Expected: `all filled`; actionlint prints nothing.

- [ ] **Step 10: Commit (owner OK first; CLA.md only after the owner approved its text)**

```bash
git add README.md CONTRIBUTING.md CODE_OF_CONDUCT.md SECURITY.md CLA.md .github
git commit -m "docs: add README, contributing guide, security policy, code of conduct and CLA"
```

---

### Task 11: Final verification and pull request

**Files:**
- Modify: `CLAUDE.md` (the "Where things are" table gains `cmd/`, `internal/`, `openapi/`, `test/fakeproviders/`, `Makefile`)
- Modify: `docs/specs/2026-11-25-rezify-core-design.md` (section 13, Phase 1 row starts with "Redis Streams queue driver passing `queuetest`")

- [ ] **Step 1: Update `CLAUDE.md` and the spec**

Add these rows to the "Where things are" table in `CLAUDE.md`:

```markdown
| `cmd/rezify`, `cmd/rezify-fakes` | The binary and the fake-provider runner for load tests |
| `internal/` | One package per concern (cli, config, health, httpserver, queue...) |
| `internal/queue/queuetest` | Contract suite every queue driver must pass |
| `openapi/rezify.yaml` | API contract; a test fails if the router differs |
| `test/fakeproviders` | Fake FCM, APNs and Web Push used by all tests |
| `Makefile` | `make check` runs every CI gate locally |
```

In the spec's roadmap (section 13), change the Phase 1 row to begin with: "Redis Streams queue driver passing `queuetest`, then tenancy, ...".

- [ ] **Step 2: Run every gate on a clean checkout**

```bash
git stash list   # must be empty
make check
make build && ./bin/rezify version
go test -race -count=3 ./internal/queue/...
```

Expected: everything passes, three times for the queue suite.

- [ ] **Step 3: Security self-review, then an independent review**

Own review checklist, answered in writing in the PR description:
- Does any log line, error or response include an env value, token, key or query string? (`grep -rn 'Getenv\|RedisURL' internal/` and read each use.)
- Does any handler read an unbounded body? (Every body read uses `MaxBytesReader` or `LimitReader`.)
- Are all workflow permissions the minimum needed, and is every action pinned to a SHA?
- Does `pull_request_target` in `cla.yml` ever check out PR code? (It must not.)

Then ask an independent reviewer (a fresh agent given only the diff, not these conclusions) for a security review. Verify every finding against the code before acting on it, fix real ones with a regression test, and list them in the PR.

- [ ] **Step 4: Commit the doc updates (owner OK first)**

```bash
git add CLAUDE.md docs/specs
git commit -m "docs: map Phase 0 layout in CLAUDE.md and spec roadmap"
```

- [ ] **Step 5: Push and open the PR (owner OK first)**

```bash
git push -u origin feat/phase-0-foundation
gh pr create --base main --title "Phase 0: foundation" --body-file /path/to/pr-body.md
gh pr view --json baseRefName -q .baseRefName   # must print main
gh pr checks --watch
```

The PR body lists: what each task added, the contract table from Task 5, the security review findings and fixes, the owner decisions taken (OpenAPI 3.0.3, Dependabot, CLA source), and what Phase 1 starts with. No AI attribution.

Expected: all CI jobs green. The owner reviews and merges.

---

## Not in Phase 0 (deliberately)

- Redis Streams driver: first task of Phase 1. It must pass `queuetest.Run` unchanged.
- PostgreSQL, migrations, sqlc, tenancy, API keys, credentials: Phase 1.
- `/metrics` and OpenTelemetry: Phase 1, with the first real worker.
- k6 load scenarios: added in Phase 1, once there is a pipeline to load. The fakes they need are ready.
- Docs site and domain verification: after the owner buys the domain.
