// Package ratelimittest holds the contract every ratelimit.Limiter must pass.
package ratelimittest

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rezify-labs/rezify/internal/ratelimit"
)

// Run checks a limiter. Keys are unique per subtest, so limiters may share a backend.
func Run(t *testing.T, newLimiter func(t *testing.T) ratelimit.Limiter) {
	t.Run("allows a burst then refuses", func(t *testing.T) { testBurst(t, newLimiter(t)) })
	t.Run("refills at the configured rate", func(t *testing.T) { testRefill(t, newLimiter(t)) })
	t.Run("keys are independent", func(t *testing.T) { testIndependent(t, newLimiter(t)) })
	t.Run("concurrent callers never exceed the burst", func(t *testing.T) { testConcurrent(t, newLimiter(t)) })
	t.Run("rejects an invalid limit", func(t *testing.T) { testInvalid(t, newLimiter(t)) })
	t.Run("peek decides without recording", func(t *testing.T) { testPeek(t, newLimiter(t)) })
}

func key(t *testing.T) string { return fmt.Sprintf("%s-%d", t.Name(), time.Now().UnixNano()) }

func allow(t *testing.T, l ratelimit.Limiter, k string, lim ratelimit.Limit) ratelimit.Decision {
	t.Helper()
	d, err := l.Allow(context.Background(), k, lim)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func testBurst(t *testing.T, l ratelimit.Limiter) {
	k, lim := key(t), ratelimit.Limit{Rate: 1, Burst: 5}
	for i := range 5 {
		if !allow(t, l, k, lim).Allowed {
			t.Fatalf("request %d of a burst of 5 refused", i+1)
		}
	}
	d := allow(t, l, k, lim)
	if d.Allowed {
		t.Fatal("6th request within the burst window allowed")
	}
	if d.RetryAfter <= 0 || d.RetryAfter > time.Second+50*time.Millisecond {
		t.Fatalf("RetryAfter = %v, want about 1s", d.RetryAfter)
	}
}

func testRefill(t *testing.T, l ratelimit.Limiter) {
	k, lim := key(t), ratelimit.Limit{Rate: 20, Burst: 1} // one request every 50ms
	if !allow(t, l, k, lim).Allowed {
		t.Fatal("first request refused")
	}
	if allow(t, l, k, lim).Allowed {
		t.Fatal("second immediate request allowed")
	}
	time.Sleep(70 * time.Millisecond)
	if !allow(t, l, k, lim).Allowed {
		t.Fatal("request after the interval refused")
	}
}

func testIndependent(t *testing.T, l ratelimit.Limiter) {
	a, b, lim := key(t)+"-a", key(t)+"-b", ratelimit.Limit{Rate: 1, Burst: 1}
	allow(t, l, a, lim)
	if allow(t, l, a, lim).Allowed {
		t.Fatal("key a not limited")
	}
	if !allow(t, l, b, lim).Allowed {
		t.Fatal("key b limited by key a's traffic")
	}
}

func testConcurrent(t *testing.T, l ratelimit.Limiter) {
	k, lim := key(t), ratelimit.Limit{Rate: 0.1, Burst: 10}
	var ok atomic.Int32
	var wg sync.WaitGroup
	for range 100 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			d, err := l.Allow(context.Background(), k, lim)
			if err == nil && d.Allowed {
				ok.Add(1)
			}
		}()
	}
	wg.Wait()
	if ok.Load() != 10 {
		t.Fatalf("100 concurrent requests with burst 10: %d allowed", ok.Load())
	}
}

func testInvalid(t *testing.T, l ratelimit.Limiter) {
	for _, lim := range []ratelimit.Limit{{Rate: 0, Burst: 1}, {Rate: 1, Burst: 0}, {Rate: -1, Burst: 5}} {
		if _, err := l.Allow(context.Background(), key(t), lim); err == nil {
			t.Errorf("limit %+v accepted", lim)
		}
		if _, err := l.Peek(context.Background(), key(t), lim); err == nil {
			t.Errorf("limit %+v accepted by Peek", lim)
		}
	}
}

func testPeek(t *testing.T, l ratelimit.Limiter) {
	k, lim := key(t), ratelimit.Limit{Rate: 1, Burst: 2}
	for range 10 {
		d, err := l.Peek(context.Background(), k, lim)
		if err != nil || !d.Allowed {
			t.Fatalf("Peek on an unused key = %+v, %v", d, err)
		}
	}
	allow(t, l, k, lim) // peeks recorded nothing: the whole burst is still there
	allow(t, l, k, lim)
	d, err := l.Peek(context.Background(), k, lim)
	if err != nil || d.Allowed || d.RetryAfter <= 0 {
		t.Fatalf("Peek on an exhausted key = %+v, %v; want refused with RetryAfter", d, err)
	}
	if allow(t, l, k, lim).Allowed {
		t.Fatal("Allow after an exhausted Peek allowed")
	}
}
