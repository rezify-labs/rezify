// Package fakeproviders imitates FCM, APNs, Web Push, HMS, Xiaomi, OPPO, vivo and Honor for tests and load tests.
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
	noAuth  map[string]bool
	stats   Stats
	nextID  atomic.Int64
}

func newCore(b Behavior) *core {
	c := &core{b: b, invalid: map[string]bool{}, noAuth: map[string]bool{}}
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

// MarkAuthRefused makes the fake answer sends to these device tokens with its
// authentication error, as if the request's credential were refused.
func (c *core) MarkAuthRefused(tokens ...string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, t := range tokens {
		c.noAuth[t] = true
	}
}

func (c *core) authRefused(token string) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.noAuth[token]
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
			c.stats.Failed.Add(1) // counted, so per-outcome totals add up in load tests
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
