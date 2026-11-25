package ratelimit_test

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	tcredis "github.com/testcontainers/testcontainers-go/modules/redis"

	"github.com/rezify-labs/rezify/internal/ratelimit"
	"github.com/rezify-labs/rezify/internal/ratelimit/ratelimittest"
)

const redisImage = "redis:7.4-alpine@sha256:7f7d30b7fdd09467bac58198a1f166dd69789d348d4fe859cccb20e0cf287fbe"

var client *redis.Client

func TestMain(m *testing.M) {
	flag.Parse()
	if testing.Short() {
		os.Exit(m.Run())
	}
	ctx := context.Background()
	ctr, err := tcredis.Run(ctx, redisImage)
	if err != nil {
		panic(err)
	}
	url, err := ctr.ConnectionString(ctx)
	if err != nil {
		panic(err)
	}
	opts, err := redis.ParseURL(url)
	if err != nil {
		panic(err)
	}
	client = redis.NewClient(opts)
	code := m.Run()
	_ = client.Close()
	_ = ctr.Terminate(ctx)
	os.Exit(code)
}

func TestMemoryContract(t *testing.T) {
	ratelimittest.Run(t, func(*testing.T) ratelimit.Limiter { return ratelimit.NewMemory(10_000) })
}

func TestRedisContract(t *testing.T) {
	if testing.Short() {
		t.Skip("needs Docker")
	}
	ratelimittest.Run(t, func(*testing.T) ratelimit.Limiter { return ratelimit.NewRedis(client, "rl-test:") })
}

func TestRedisKeysExpire(t *testing.T) {
	if testing.Short() {
		t.Skip("needs Docker")
	}
	l := ratelimit.NewRedis(client, "rl-ttl:")
	if _, err := l.Allow(context.Background(), "k", ratelimit.Limit{Rate: 10, Burst: 1}); err != nil {
		t.Fatal(err)
	}
	ttl, err := client.PTTL(context.Background(), "rl-ttl:k").Result()
	if err != nil || ttl <= 0 || ttl > 2*time.Second {
		t.Fatalf("limiter key TTL = %v, %v; want a short expiry so idle keys leave Redis", ttl, err)
	}
}

func TestRedisStoresExactTimes(t *testing.T) {
	if testing.Short() {
		t.Skip("needs Docker")
	}
	l := ratelimit.NewRedis(client, "rl-exact:")
	if _, err := l.Allow(context.Background(), "k", ratelimit.Limit{Rate: 1, Burst: 1}); err != nil {
		t.Fatal(err)
	}
	v, err := client.Get(context.Background(), "rl-exact:k").Result()
	if err != nil || strings.ContainsAny(v, "e.") || len(v) < 16 {
		t.Fatalf("stored %q, %v; want whole microseconds written out in full", v, err)
	}
}

func TestMemoryEvictsATenth(t *testing.T) {
	m := ratelimit.NewMemory(100)
	long := ratelimit.Limit{Rate: 0.001, Burst: 1} // entries live 1000s
	for i := range 101 {
		if _, err := m.Allow(context.Background(), fmt.Sprint(i), long); err != nil {
			t.Fatal(err)
		}
	}
	if n := m.Len(); n < 85 || n > 100 {
		t.Fatalf("after overflowing 100 live keys: %d kept, want about 91 (a tenth evicted, not all)", n)
	}
}

func TestFallbackDoesNotFallBackWhenTheCallerGivesUp(t *testing.T) {
	if testing.Short() {
		t.Skip("needs Docker")
	}
	sec := ratelimit.NewMemory(100)
	f := &ratelimit.Fallback{Primary: ratelimit.NewRedis(client, "rl-cancel:"), Secondary: sec, Timeout: time.Second}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := f.Allow(ctx, "k", ratelimit.Limit{Rate: 1, Burst: 1}); err == nil {
		t.Fatal("cancelled call answered; want the context error, not the memory limiter's decision")
	}
	if sec.Len() != 0 {
		t.Fatal("cancelled call reached the secondary")
	}
}

func TestMemoryStaysBounded(t *testing.T) {
	m := ratelimit.NewMemory(100)
	for i := range 10_000 {
		if _, err := m.Allow(context.Background(), string(rune(i)), ratelimit.Limit{Rate: 0.001, Burst: 1}); err != nil {
			t.Fatal(err)
		}
	}
	if n := m.Len(); n > 100 {
		t.Fatalf("memory limiter holds %d keys, max 100", n)
	}
}

type failing struct{ calls atomic.Int32 }

func (f *failing) Allow(context.Context, string, ratelimit.Limit) (ratelimit.Decision, error) {
	f.calls.Add(1)
	return ratelimit.Decision{}, errors.New("redis down")
}

func (f *failing) Peek(ctx context.Context, k string, l ratelimit.Limit) (ratelimit.Decision, error) {
	return f.Allow(ctx, k, l)
}

func (f *failing) Charge(ctx context.Context, k string, l ratelimit.Limit) error {
	_, err := f.Allow(ctx, k, l)
	return err
}

func TestFallbackContract(t *testing.T) {
	ratelimittest.Run(t, func(*testing.T) ratelimit.Limiter {
		return &ratelimit.Fallback{Primary: &failing{}, Secondary: ratelimit.NewMemory(10_000)}
	})
}

func TestFallbackLimitsWhenPrimaryFails(t *testing.T) {
	p := &failing{}
	var seen int
	f := &ratelimit.Fallback{Primary: p, Secondary: ratelimit.NewMemory(100), Timeout: time.Second, OnErr: func(error) { seen++ }}
	lim := ratelimit.Limit{Rate: 1, Burst: 1}
	if d, err := f.Allow(context.Background(), "k", lim); err != nil || !d.Allowed {
		t.Fatalf("first = %+v, %v", d, err)
	}
	if d, err := f.Allow(context.Background(), "k", lim); err != nil || d.Allowed {
		t.Fatalf("second = %+v, %v; want refused by the secondary, not waved through", d, err)
	}
	if p.calls.Load() != 2 || seen != 2 {
		t.Fatalf("primary calls %d, errors reported %d; want 2 and 2", p.calls.Load(), seen)
	}
}

func TestFallbackTimesOutSlowPrimary(t *testing.T) {
	if testing.Short() {
		t.Skip("needs Docker")
	}
	slow := redis.NewClient(&redis.Options{Addr: "10.255.255.1:6379", DialTimeout: 5 * time.Second}) // unroutable: dials hang
	defer func() { _ = slow.Close() }()
	f := &ratelimit.Fallback{Primary: ratelimit.NewRedis(slow, "x:"), Secondary: ratelimit.NewMemory(100), Timeout: 100 * time.Millisecond}
	start := time.Now()
	if d, err := f.Allow(context.Background(), "k", ratelimit.Limit{Rate: 1, Burst: 1}); err != nil || !d.Allowed {
		t.Fatalf("Allow = %+v, %v", d, err)
	}
	if el := time.Since(start); el > time.Second {
		t.Fatalf("a hanging primary held the call for %v; want the timeout", el)
	}
}
