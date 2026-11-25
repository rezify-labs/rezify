package ratelimit_test

import (
	"context"
	"flag"
	"os"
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
