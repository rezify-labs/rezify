package api

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestEnvCacheSharesOneLoadPerKey(t *testing.T) {
	var loads atomic.Int32
	release := make(chan struct{})
	c := newEnvCache(time.Minute, func(context.Context, string) (clientEnv, bool, error) {
		loads.Add(1)
		<-release
		return clientEnv{id: uuid.New()}, true, nil
	})
	var wg sync.WaitGroup
	for range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, found, err := c.get(context.Background(), "pk_live_x1"); err != nil || !found {
				t.Error(found, err)
			}
		}()
	}
	time.Sleep(50 * time.Millisecond)
	close(release)
	wg.Wait()
	if n := loads.Load(); n != 1 {
		t.Fatalf("50 concurrent lookups of a cold key: %d loads, want 1", n)
	}
	if _, _, _ = c.get(context.Background(), "pk_live_x1"); loads.Load() != 1 {
		t.Fatal("a cached key was loaded again")
	}
}

func TestEnvCacheExpires(t *testing.T) {
	var loads atomic.Int32
	c := newEnvCache(20*time.Millisecond, func(context.Context, string) (clientEnv, bool, error) {
		loads.Add(1)
		return clientEnv{}, false, nil
	})
	_, _, _ = c.get(context.Background(), "pk_test_k")
	_, _, _ = c.get(context.Background(), "pk_test_k")
	time.Sleep(40 * time.Millisecond)
	_, _, _ = c.get(context.Background(), "pk_test_k")
	if n := loads.Load(); n != 2 {
		t.Fatalf("loads = %d, want 2 (one cached hit, one reload after expiry)", n)
	}
}

func TestEnvCacheStaysBounded(t *testing.T) {
	c := newEnvCache(time.Hour, func(_ context.Context, pk string) (clientEnv, bool, error) {
		return clientEnv{}, pk[len("pk_test_")] == 'f', nil // "f..." keys exist, others do not
	})
	ctx := context.Background()
	for i := range maxCachedMisses + 5_000 {
		_, _, _ = c.get(ctx, fmt.Sprint("pk_test_m", i))
	}
	for i := range maxCachedEnvs + 500 {
		_, _, _ = c.get(ctx, fmt.Sprint("pk_test_f", i))
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	found := len(c.entries) - c.misses
	if c.misses > maxCachedMisses || found > maxCachedEnvs || c.misses < maxCachedMisses/2 {
		t.Fatalf("misses %d (max %d), found %d (max %d)", c.misses, maxCachedMisses, found, maxCachedEnvs)
	}
	counted := 0
	for _, e := range c.entries {
		if !e.found {
			counted++
		}
	}
	if counted != c.misses {
		t.Fatalf("miss counter %d disagrees with %d cached misses", c.misses, counted)
	}
}

// Malformed keys are refused without a load and never cached: headers can be 64 KiB, so
// caching them would let anyone fill memory.
func TestEnvCacheRefusesMalformedKeysWithoutCaching(t *testing.T) {
	var loads atomic.Int32
	c := newEnvCache(time.Hour, func(context.Context, string) (clientEnv, bool, error) {
		loads.Add(1)
		return clientEnv{}, false, nil
	})
	for _, pk := range []string{"", "pk_live_", "pk_live_" + strings.Repeat("a", 60_000), "rzf_live_abc", "pk_test_a-b", "pk_test_ä"} {
		if _, found, err := c.get(context.Background(), pk); found || err != nil {
			t.Fatalf("%.20q: found=%v err=%v", pk, found, err)
		}
	}
	c.mu.Lock()
	n := len(c.entries)
	c.mu.Unlock()
	if n != 0 || loads.Load() != 0 {
		t.Fatalf("malformed keys: %d cached, %d loads; want none", n, loads.Load())
	}
}

// An expired miss that turns into a hit while the cache is full keeps the counter exact.
func TestEnvCacheMissTurningIntoHitKeepsCount(t *testing.T) {
	exists := false
	c := newEnvCache(time.Millisecond, func(context.Context, string) (clientEnv, bool, error) { return clientEnv{}, exists, nil })
	ctx := context.Background()
	_, _, _ = c.get(ctx, "pk_test_new")
	c.mu.Lock()
	for i := range maxCachedEnvs { // fill the known-key side
		c.entries[fmt.Sprint("pk_test_k", i)] = cachedEnv{found: true, expires: time.Now().Add(time.Hour)}
	}
	c.mu.Unlock()
	time.Sleep(5 * time.Millisecond)
	exists = true
	_, _, _ = c.get(ctx, "pk_test_new")
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.misses != 0 {
		t.Fatalf("misses = %d after the only miss became a hit, want 0", c.misses)
	}
}
