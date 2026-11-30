package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/rezify-labs/rezify/internal/auth"
	"github.com/rezify-labs/rezify/internal/config"
	"github.com/rezify-labs/rezify/internal/httpserver"
	"github.com/rezify-labs/rezify/internal/pipeline"
	"github.com/rezify-labs/rezify/internal/provider"
	"github.com/rezify-labs/rezify/internal/ratelimit"
	"github.com/rezify-labs/rezify/internal/secrets"
	"github.com/rezify-labs/rezify/internal/store/storetest"
	"github.com/rezify-labs/rezify/test/fakeproviders"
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
	_ = resp.Body.Close()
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

func TestRealtimeNeedsDatabase(t *testing.T) {
	t.Setenv("REZIFY_QUEUE_DRIVER", "memory")
	err := Run(context.Background(), []string{"serve", "--roles", "realtime"}, io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "realtime roles need REZIFY_DATABASE_URL") {
		t.Fatalf("err = %v", err)
	}
}

func TestMigrateNeedsDatabaseURL(t *testing.T) {
	t.Setenv("REZIFY_QUEUE_DRIVER", "memory")
	t.Setenv("REZIFY_MIGRATION_DATABASE_URL", "")
	err := Run(context.Background(), []string{"migrate"}, io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "REZIFY_MIGRATION_DATABASE_URL") {
		t.Fatalf("err = %v", err)
	}
}

func TestKeysGenerate(t *testing.T) {
	var out bytes.Buffer
	if err := Run(context.Background(), []string{"keys", "generate"}, &out, io.Discard); err != nil {
		t.Fatal(err)
	}
	if _, err := secrets.ParseKeyRing("1:" + strings.TrimSpace(out.String())); err != nil {
		t.Fatalf("generated key is not usable: %v", err)
	}
}

func TestKeysRotateNeedsConfig(t *testing.T) {
	t.Setenv("REZIFY_QUEUE_DRIVER", "memory")
	t.Setenv("REZIFY_DATABASE_URL", "")
	err := Run(context.Background(), []string{"keys", "rotate"}, io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "REZIFY_MASTER_KEYS") {
		t.Fatalf("err = %v", err)
	}
}

func TestRateLimiterChoice(t *testing.T) {
	quiet := slog.New(slog.DiscardHandler)
	l, done, err := rateLimiter(config.Config{}, quiet)
	if err != nil {
		t.Fatal(err)
	}
	done()
	if _, ok := l.(*ratelimit.Memory); !ok {
		t.Fatalf("without Redis: %T, want *ratelimit.Memory", l)
	}

	// Nothing listens on port 1: the Redis limiter fails and the memory one takes over.
	var logs bytes.Buffer
	l, done, err = rateLimiter(config.Config{RedisURL: "redis://:s3cret@127.0.0.1:1/0"}, slog.New(slog.NewJSONHandler(&logs, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	lim := ratelimit.Limit{Rate: 1, Burst: 1}
	if d, err := l.Allow(context.Background(), "k", lim); err != nil || !d.Allowed {
		t.Fatalf("first = %+v, %v", d, err)
	}
	if d, err := l.Allow(context.Background(), "k", lim); err != nil || d.Allowed {
		t.Fatalf("second = %+v, %v; want refused by the fallback", d, err)
	}
	if n := strings.Count(logs.String(), "Redis failed"); n != 1 {
		t.Fatalf("logged the Redis failure %d times, want once per 10s:\n%s", n, logs.String())
	}
	if strings.Contains(logs.String(), "s3cret") {
		t.Fatal("log leaks the Redis password")
	}
}

// A Redis that accepts connections and never answers must not hold requests: each limiter
// call gives up at the timeout and the memory limiter decides.
func TestRateLimiterCutsOffAHungRedis(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	var mu sync.Mutex
	var conns []net.Conn
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			conns = append(conns, c) // held open, never read or answered
			mu.Unlock()
		}
	}()
	defer func() {
		mu.Lock()
		for _, c := range conns {
			_ = c.Close()
		}
		mu.Unlock()
	}()
	l, done, err := rateLimiter(config.Config{RedisURL: "redis://" + ln.Addr().String()}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	start := time.Now()
	var wg sync.WaitGroup
	for i := range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := l.Allow(context.Background(), fmt.Sprint(i), ratelimit.Limit{Rate: 1, Burst: 1}); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if el := time.Since(start); el > time.Second {
		t.Fatalf("50 calls against a hung Redis took %v; want each cut off at 250ms", el)
	}
}

func TestDeviceLimiterIsSeparate(t *testing.T) {
	quiet := slog.New(slog.DiscardHandler)
	mem, done, _ := rateLimiter(config.Config{}, quiet)
	done()
	if d := deviceLimiter(mem); d == mem {
		t.Fatal("memory: device limiter shares the main limiter's memory")
	}
	red, done, _ := rateLimiter(config.Config{RedisURL: "redis://127.0.0.1:1/0"}, quiet)
	defer done()
	f, ok := deviceLimiter(red).(*ratelimit.Fallback)
	main := red.(*ratelimit.Fallback) //nolint:forcetypeassert // rateLimiter returns a Fallback with Redis
	if !ok || f.Primary != main.Primary || f.Secondary == main.Secondary || f.Timeout != main.Timeout {
		t.Fatal("redis: device limiter must share Redis but not the memory fallback")
	}
}

// The scheduler role starts, leads and stops cleanly with the process.
func TestServeRunsTheSchedulerRole(t *testing.T) {
	url := storetest.URL(t)
	t.Setenv("REZIFY_QUEUE_DRIVER", "memory")
	t.Setenv("REZIFY_DATABASE_URL", url)
	t.Setenv("REZIFY_HTTP_ADDR", "127.0.0.1:0")
	t.Setenv("REZIFY_MASTER_KEYS", "1:"+secrets.GenerateKey())
	var logs syncBuffer
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Run(ctx, []string{"serve", "--roles", "all"}, io.Discard, &logs) }()
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(logs.String(), "scheduler: leading") && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("serve --roles all: %v\n%s", err, logs.String())
	}
	if !strings.Contains(logs.String(), "scheduler: leading") {
		t.Fatalf("the scheduler never led:\n%s", logs.String())
	}
}

func TestSchedulerRoleNeedsADatabase(t *testing.T) {
	t.Setenv("REZIFY_QUEUE_DRIVER", "memory")
	t.Setenv("REZIFY_DATABASE_URL", "")
	err := Run(context.Background(), []string{"serve", "--roles", "scheduler"}, io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "REZIFY_DATABASE_URL") {
		t.Fatalf("err = %v", err)
	}
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func TestMemoryQueueNeedsEveryRole(t *testing.T) {
	t.Setenv("REZIFY_QUEUE_DRIVER", "memory")
	t.Setenv("REZIFY_DATABASE_URL", "postgres://u@127.0.0.1:1/x")
	for _, roles := range []string{"api", "scheduler", "api,scheduler"} {
		err := Run(context.Background(), []string{"serve", "--roles", roles}, io.Discard, io.Discard)
		if err == nil || !strings.Contains(err.Error(), "--roles all") {
			t.Errorf("--roles %s with the memory queue: %v", roles, err)
		}
	}
}

// End to end through one process: a notification sent over HTTP is planned by the
// planner role.
func TestServeSendsAndPlans(t *testing.T) {
	st := storetest.Get(t)
	dev, _ := storetest.NewEnvs(t, st)
	svc := storetest.NewService(t, st)
	key, _, err := auth.New(st).CreateKey(context.Background(), auth.CreateKeyRequest{ServiceID: svc, EnvIDs: []uuid.UUID{dev}, Scopes: []string{auth.ScopeSend}, Actor: "test"})
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("REZIFY_QUEUE_DRIVER", "memory")
	t.Setenv("REZIFY_DATABASE_URL", storetest.URL(t))
	t.Setenv("REZIFY_HTTP_ADDR", "127.0.0.1:0")
	t.Setenv("REZIFY_MASTER_KEYS", "1:"+secrets.GenerateKey())
	var logs syncBuffer
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Run(ctx, []string{"serve", "--roles", "all"}, io.Discard, &logs) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	addr := ""
	for deadline := time.Now().Add(5 * time.Second); addr == "" && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		for _, line := range strings.Split(logs.String(), "\n") {
			if strings.Contains(line, `"msg":"http listening"`) {
				var l struct{ Addr string }
				_ = json.Unmarshal([]byte(line), &l)
				addr = l.Addr
			}
		}
	}
	if addr == "" {
		t.Fatalf("server never listened:\n%s", logs.String())
	}
	base := "http://" + addr + "/v1/environments/" + dev.String() + "/notifications"
	do := func(method, url, body string) (int, string) {
		req, _ := http.NewRequestWithContext(context.Background(), method, url, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	code, body := do(http.MethodPost, base, `{"audience":{"subscribers":{"externalIds":["u1"]}},"content":{"title":"hi"}}`)
	if code != 200 {
		t.Fatalf("send: %d %s", code, body)
	}
	var sent struct{ Notification struct{ ID string } }
	_ = json.Unmarshal([]byte(body), &sent)
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if _, body = do(http.MethodGet, base+"/"+sent.Notification.ID, ""); strings.Contains(body, "PLANNED") {
			return
		}
	}
	t.Fatalf("notification never planned: %s", body)
}

func TestWorkerRoleNeedsMasterKeys(t *testing.T) {
	t.Setenv("REZIFY_QUEUE_DRIVER", "memory")
	t.Setenv("REZIFY_DATABASE_URL", "postgres://u@127.0.0.1:1/x")
	t.Setenv("REZIFY_MASTER_KEYS", "")
	err := Run(context.Background(), []string{"serve", "--roles", "all"}, io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "REZIFY_MASTER_KEYS") {
		t.Fatalf("err = %v", err)
	}
}

// With REZIFY_TEST_PROVIDER_URL, every HTTP provider sends to the fakes there.
func TestTestProviderURLPointsProvidersAtTheFakes(t *testing.T) {
	all := fakeproviders.NewAll(fakeproviders.Behavior{})
	srv := httptest.NewServer(all.Handler())
	defer srv.Close()
	creds, err := fakeproviders.LoadCredentials()
	if err != nil {
		t.Fatal(err)
	}
	f := providerFactories(config.Config{TestProviderURL: srv.URL}, nil)
	for name, cred := range creds {
		s, err := f[name](cred)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		r := s.Send(context.Background(), provider.Target{Token: name + "-token", CollapseID: "n1"}, pipeline.Message{Title: "Hi", Body: "There"})
		if r.Class != provider.Sent {
			t.Errorf("%s: %+v", name, r)
		}
	}
	if n := all.Accepted(); n != int64(len(creds)) {
		t.Fatalf("the fakes accepted %d of %d", n, len(creds))
	}
	for _, name := range []string{"apns", "webpush", "unifiedpush"} {
		if f[name] == nil {
			t.Errorf("%s has no factory", name)
		}
	}
}
