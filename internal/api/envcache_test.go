package api

import (
	"context"
	"fmt"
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
			if _, found, err := c.get(context.Background(), "pk_live_x"); err != nil || !found {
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
	if _, _, _ = c.get(context.Background(), "pk_live_x"); loads.Load() != 1 {
		t.Fatal("a cached key was loaded again")
	}
}

func TestEnvCacheExpires(t *testing.T) {
	var loads atomic.Int32
	c := newEnvCache(20*time.Millisecond, func(context.Context, string) (clientEnv, bool, error) {
		loads.Add(1)
		return clientEnv{}, false, nil
	})
	_, _, _ = c.get(context.Background(), "k")
	_, _, _ = c.get(context.Background(), "k")
	time.Sleep(40 * time.Millisecond)
	_, _, _ = c.get(context.Background(), "k")
	if n := loads.Load(); n != 2 {
		t.Fatalf("loads = %d, want 2 (one cached hit, one reload after expiry)", n)
	}
}

func TestEnvCacheStaysBounded(t *testing.T) {
	c := newEnvCache(time.Hour, func(_ context.Context, pk string) (clientEnv, bool, error) {
		return clientEnv{}, pk[0] == 'f', nil // "f..." keys exist, others do not
	})
	ctx := context.Background()
	for i := range maxCachedMisses + 5_000 {
		_, _, _ = c.get(ctx, fmt.Sprint("m", i))
	}
	for i := range maxCachedEnvs + 500 {
		_, _, _ = c.get(ctx, fmt.Sprint("f", i))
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
