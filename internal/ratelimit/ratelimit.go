// Package ratelimit limits request rates with GCRA (the generic cell rate algorithm): one
// timestamp per key, exact at any rate, no background refill. Two implementations share
// one contract (ratelimittest): Redis for several instances, memory for one.
package ratelimit

import (
	"context"
	"errors"
	"math"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
)

// Limit allows Rate requests per second on average, with bursts of up to Burst at once.
type Limit struct {
	Rate  float64
	Burst int
}

// Valid reports whether the limit can be enforced.
func (l Limit) Valid() bool { return l.Rate > 0 && l.Burst >= 1 && !math.IsInf(l.Rate, 0) }

func (l Limit) interval() time.Duration { return time.Duration(float64(time.Second) / l.Rate) }

// Decision is the outcome of one request.
type Decision struct {
	Allowed    bool
	RetryAfter time.Duration // when Allowed is false: how long until one request fits
}

// Limiter decides whether a request under key may proceed.
type Limiter interface {
	// Allow decides and, when allowed, records the request.
	Allow(ctx context.Context, key string, l Limit) (Decision, error)
	// Peek reports what Allow would decide, without recording anything. It lets a
	// caller charge only some outcomes, such as failed logins.
	Peek(ctx context.Context, key string, l Limit) (Decision, error)
}

var errInvalid = errors.New("ratelimit: rate must be positive and burst at least 1")

// Memory is a Limiter for a single instance. Its memory is bounded: when it holds max
// keys, expired ones are dropped, and if none are, the whole table is cleared (briefly
// forgiving every client rather than growing without limit).
type Memory struct {
	mu  sync.Mutex
	max int
	tat map[string]time.Time // theoretical arrival time per key
	now func() time.Time
}

// NewMemory returns a limiter holding at most max keys.
func NewMemory(max int) *Memory {
	return &Memory{max: max, tat: map[string]time.Time{}, now: time.Now}
}

// Allow implements Limiter.
func (m *Memory) Allow(_ context.Context, key string, l Limit) (Decision, error) {
	return m.decide(key, l, true)
}

// Peek implements Limiter.
func (m *Memory) Peek(_ context.Context, key string, l Limit) (Decision, error) {
	return m.decide(key, l, false)
}

func (m *Memory) decide(key string, l Limit, record bool) (Decision, error) {
	if !l.Valid() {
		return Decision{}, errInvalid
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	interval := l.interval()
	tat := m.tat[key]
	if tat.Before(now) {
		tat = now
	}
	newTAT := tat.Add(interval)
	if allowAt := newTAT.Add(-interval * time.Duration(l.Burst)); allowAt.After(now) {
		return Decision{RetryAfter: allowAt.Sub(now)}, nil
	}
	if !record {
		return Decision{Allowed: true}, nil
	}
	if _, known := m.tat[key]; !known && len(m.tat) >= m.max {
		for k, t := range m.tat {
			if !t.After(now) {
				delete(m.tat, k)
			}
		}
		if len(m.tat) >= m.max {
			clear(m.tat)
		}
	}
	m.tat[key] = newTAT
	return Decision{Allowed: true}, nil
}

// gcraScript decides and records one request atomically, on Redis's clock.
// KEYS: 1 limiter key. ARGV: 1 interval (µs), 2 burst window (µs = interval × burst),
// 3 record (1) or only peek (0).
// Returns {allowed (1/0), retry after (µs)}.
var gcraScript = redis.NewScript(`
local t = redis.call('TIME')
local now = tonumber(t[1]) * 1000000 + tonumber(t[2])
local interval = tonumber(ARGV[1])
local window = tonumber(ARGV[2])
local tat = tonumber(redis.call('GET', KEYS[1]) or now)
if tat < now then tat = now end
local new_tat = tat + interval
local allow_at = new_tat - window
if allow_at > now then
  return {0, allow_at - now}
end
if ARGV[3] == '0' then return {1, 0} end
redis.call('SET', KEYS[1], new_tat, 'PX', math.ceil((new_tat - now) / 1000) + 1)
return {1, 0}
`)

// Redis is a Limiter shared by every instance.
type Redis struct {
	rdb    redis.UniversalClient
	prefix string
}

// NewRedis returns a limiter storing state under prefix in rdb.
func NewRedis(rdb redis.UniversalClient, prefix string) *Redis {
	return &Redis{rdb: rdb, prefix: prefix}
}

// Allow implements Limiter.
func (r *Redis) Allow(ctx context.Context, key string, l Limit) (Decision, error) {
	return r.decide(ctx, key, l, 1)
}

// Peek implements Limiter.
func (r *Redis) Peek(ctx context.Context, key string, l Limit) (Decision, error) {
	return r.decide(ctx, key, l, 0)
}

func (r *Redis) decide(ctx context.Context, key string, l Limit, record int) (Decision, error) {
	if !l.Valid() {
		return Decision{}, errInvalid
	}
	interval := l.interval().Microseconds()
	if interval < 1 {
		interval = 1
	}
	res, err := gcraScript.Run(ctx, r.rdb, []string{r.prefix + key}, interval, interval*int64(l.Burst), record).Int64Slice()
	if err != nil {
		return Decision{}, err
	}
	if len(res) != 2 {
		return Decision{}, errors.New("ratelimit: unexpected reply from Redis")
	}
	if res[0] == 1 {
		return Decision{Allowed: true}, nil
	}
	return Decision{RetryAfter: time.Duration(res[1]) * time.Microsecond}, nil
}

// Len reports how many keys the limiter holds.
func (m *Memory) Len() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.tat)
}

// Fallback uses primary and, when primary fails (Redis unreachable or slow), secondary.
// A Redis outage then degrades limits to per-instance budgets instead of none at all.
// onErr sees every primary failure; it should throttle its own logging.
type Fallback struct {
	Primary, Secondary Limiter
	Timeout            time.Duration // bounds each primary call; 0 means none
	OnErr              func(error)
}

// Allow implements Limiter.
func (f *Fallback) Allow(ctx context.Context, key string, l Limit) (Decision, error) {
	return f.call(ctx, key, l, Limiter.Allow)
}

// Peek implements Limiter.
func (f *Fallback) Peek(ctx context.Context, key string, l Limit) (Decision, error) {
	return f.call(ctx, key, l, Limiter.Peek)
}

func (f *Fallback) call(ctx context.Context, key string, l Limit, op func(Limiter, context.Context, string, Limit) (Decision, error)) (Decision, error) {
	pctx := ctx
	if f.Timeout > 0 {
		var cancel context.CancelFunc
		pctx, cancel = context.WithTimeout(ctx, f.Timeout)
		defer cancel()
	}
	d, err := op(f.Primary, pctx, key, l)
	if err == nil || errors.Is(err, errInvalid) {
		return d, err
	}
	if f.OnErr != nil {
		f.OnErr(err)
	}
	return op(f.Secondary, ctx, key, l)
}
