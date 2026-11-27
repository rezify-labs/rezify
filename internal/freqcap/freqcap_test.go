package freqcap_test

import (
	"context"
	"flag"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	tcredis "github.com/testcontainers/testcontainers-go/modules/redis"

	"github.com/rezify-labs/rezify/internal/freqcap"
	"github.com/rezify-labs/rezify/internal/freqcap/freqcaptest"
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
	freqcaptest.Run(t, func(*testing.T) freqcap.Capper { return freqcap.NewMemory(10_000) })
}

func TestRedisContract(t *testing.T) {
	if testing.Short() {
		t.Skip("needs Docker")
	}
	freqcaptest.Run(t, func(*testing.T) freqcap.Capper { return freqcap.NewRedis(client, "cap-test:") })
}

// A subscriber's key holds at most MaxCount entries however many capped sends arrive,
// and lives as long as the longest window that wrote to it, never shorter.
func TestRedisKeysAreBounded(t *testing.T) {
	if testing.Short() {
		t.Skip("needs Docker")
	}
	ctx := context.Background()
	c := freqcap.NewRedis(client, "cap-bound:")
	env, sub := uuid.New(), uuid.New()
	long := freqcap.Cap{Count: freqcap.MaxCount, Window: 2 * time.Hour}
	// A key written once expires too.
	once := uuid.New()
	if _, err := c.Admit(ctx, freqcap.Key{Env: env, Category: "promo", Notification: uuid.New()}, long, []uuid.UUID{once}); err != nil {
		t.Fatal(err)
	}
	if ttl := client.PTTL(ctx, "cap-bound:s:"+string(env[:])+"promo:"+string(once[:])).Val(); ttl <= time.Hour {
		t.Fatalf("a new key's TTL is %v; want the 2h window", ttl)
	}
	_ = client.Del(ctx, "cap-bound:s:"+string(env[:])+"promo:"+string(once[:]))
	for range freqcap.MaxCount + 20 {
		if _, err := c.Admit(ctx, freqcap.Key{Env: env, Category: "promo", Notification: uuid.New()}, long, []uuid.UUID{sub}); err != nil {
			t.Fatal(err)
		}
	}
	keys, err := client.Keys(ctx, "cap-bound:s:*").Result()
	if err != nil || len(keys) != 1 {
		t.Fatalf("keys %d, %v; want one per subscriber and category", len(keys), err)
	}
	if w, err := client.Keys(ctx, "cap-bound:w:*").Result(); err != nil || len(w) != 1 {
		t.Fatalf("longest-window keys %d, %v; want one per category", len(w), err)
	}
	if n := client.ZCard(ctx, keys[0]).Val(); n > freqcap.MaxCount {
		t.Fatalf("key holds %d entries; want at most %d", n, freqcap.MaxCount)
	}
	// A shorter window afterwards does not shorten the key's life.
	if _, err := c.Admit(ctx, freqcap.Key{Env: env, Category: "promo", Notification: uuid.New()}, freqcap.Cap{Count: 100, Window: time.Minute}, []uuid.UUID{sub}); err != nil {
		t.Fatal(err)
	}
	if ttl := client.PTTL(ctx, keys[0]).Val(); ttl < time.Hour || ttl > 2*time.Hour {
		t.Fatalf("TTL %v; want the longest window (2h)", ttl)
	}
}

// Memory holds at most max subscriber counters.
func TestMemoryStaysBounded(t *testing.T) {
	m := freqcap.NewMemory(100)
	env := uuid.New()
	for range 1000 {
		if _, err := m.Admit(context.Background(), freqcap.Key{Env: env, Category: "promo", Notification: uuid.New()}, freqcap.Cap{Count: 1, Window: time.Hour}, []uuid.UUID{uuid.New()}); err != nil {
			t.Fatal(err)
		}
	}
	if n := m.Len(); n > 100 {
		t.Fatalf("memory holds %d counters; want at most 100", n)
	}
}

// Short windows let sends pile up past any count; the log still keeps only MaxCount.
func TestRedisLogIsTrimmed(t *testing.T) {
	if testing.Short() {
		t.Skip("needs Docker")
	}
	ctx := context.Background()
	c := freqcap.NewRedis(client, "cap-trim:")
	env, sub := uuid.New(), uuid.New()
	// A long-window workflow of the category keeps the log alive between the short sends.
	if _, err := c.Admit(ctx, freqcap.Key{Env: env, Category: "promo", Notification: uuid.New()}, freqcap.Cap{Count: 1, Window: time.Hour}, []uuid.UUID{uuid.New()}); err != nil {
		t.Fatal(err)
	}
	for range freqcap.MaxCount + 20 {
		if _, err := c.Admit(ctx, freqcap.Key{Env: env, Category: "promo", Notification: uuid.New()}, freqcap.Cap{Count: 1, Window: time.Millisecond}, []uuid.UUID{sub}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Millisecond)
	}
	if n := client.ZCard(ctx, "cap-trim:s:"+string(env[:])+"promo:"+string(sub[:])).Val(); n != freqcap.MaxCount {
		t.Fatalf("log holds %d entries; want %d", n, freqcap.MaxCount)
	}
}
