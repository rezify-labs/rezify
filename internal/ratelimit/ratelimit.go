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

// Bounds on a Limit. Rates are enforced to the microsecond (Redis's clock), so above
// 10,000/s they are exact to within 5% at worst; the window (Burst requests' worth of
// time) is capped so no arithmetic can overflow.
const (
	MinRate   = 0.001
	MaxRate   = 100_000
	MaxWindow = 24 * time.Hour
)

// debtWindows caps how far Charge can push a key into the future, in windows, so a
// flood of failures cannot lock an address out indefinitely.
const debtWindows = 10

// Valid reports whether the limit can be enforced.
func (l Limit) Valid() bool {
	return l.Rate >= MinRate && l.Rate <= MaxRate && l.Burst >= 1 &&
		int64(l.Burst) <= int64(MaxWindow/l.interval()) // division: the product could overflow
}

// interval is the time one request uses up, rounded to the microsecond as on Redis.
func (l Limit) interval() time.Duration {
	if !(l.Rate >= MinRate) { // also false for NaN
		return MaxWindow + 1
	}
	return time.Duration(math.Max(1, math.Round(1e6/l.Rate))) * time.Microsecond
}

// Decision is the outcome of one request.
type Decision struct {
	Allowed    bool
	RetryAfter time.Duration // when Allowed is false: how long until one request fits
}

// Limiter decides whether a request under key may proceed.
type Limiter interface {
	// Allow decides and, when allowed, records the request.
	Allow(ctx context.Context, key string, l Limit) (Decision, error)
	// Peek reports what Allow would decide, without recording anything.
	Peek(ctx context.Context, key string, l Limit) (Decision, error)
	// Charge records a request whatever the current state, so outcomes known only
	// afterwards (failed logins) are always paid for, even when concurrent requests
	// all passed Peek. The debt is capped at debtWindows windows.
	Charge(ctx context.Context, key string, l Limit) error
}

type mode int

const (
	modePeek mode = iota
	modeAllow
	modeCharge
)

var errInvalid = errors.New("ratelimit: rate must be positive and burst at least 1")

// Memory is a Limiter for a single instance. Its memory is bounded: when it holds max
// keys, expired ones are dropped and, if that frees less than a tenth, arbitrary keys
// are dropped until a tenth is free. The sweep is therefore paid once per max/10 new
// keys, and an attacker filling the table forgives a tenth of clients, not all.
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
	return m.decide(key, l, modeAllow)
}

// Peek implements Limiter.
func (m *Memory) Peek(_ context.Context, key string, l Limit) (Decision, error) {
	return m.decide(key, l, modePeek)
}

// Charge implements Limiter.
func (m *Memory) Charge(_ context.Context, key string, l Limit) error {
	_, err := m.decide(key, l, modeCharge)
	return err
}

func (m *Memory) decide(key string, l Limit, md mode) (Decision, error) {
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
	window := interval * time.Duration(l.Burst)
	if md == modeCharge {
		newTAT = minTime(newTAT, now.Add(window*debtWindows))
	} else if allowAt := newTAT.Add(-window); allowAt.After(now) {
		return Decision{RetryAfter: allowAt.Sub(now)}, nil
	}
	if md == modePeek {
		return Decision{Allowed: true}, nil
	}
	if _, known := m.tat[key]; !known && len(m.tat) >= m.max {
		m.evict(now)
	}
	m.tat[key] = newTAT
	return Decision{Allowed: true}, nil
}

func (m *Memory) evict(now time.Time) {
	for k, t := range m.tat {
		if !t.After(now) {
			delete(m.tat, k)
		}
	}
	keep := m.max - max(1, m.max/10)
	for k := range m.tat { // map order is unspecified: which keys go is not predictable
		if len(m.tat) <= keep {
			break
		}
		delete(m.tat, k)
	}
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

// gcraScript decides and records one request atomically, on Redis's clock.
// KEYS: 1 limiter key. ARGV: 1 interval (µs), 2 burst window (µs = interval × burst),
// 3 mode (0 peek, 1 allow, 2 charge), 4 debt cap (µs).
// Returns {allowed (1/0), retry after (µs)}. Times are whole microseconds, well inside
// the 2^53 a Lua number holds exactly; they are stored with %.0f so none are rounded.
var gcraScript = redis.NewScript(`
local t = redis.call('TIME')
local now = tonumber(t[1]) * 1000000 + tonumber(t[2])
local interval = tonumber(ARGV[1])
local window = tonumber(ARGV[2])
local tat = tonumber(redis.call('GET', KEYS[1]) or now)
if tat < now then tat = now end
local new_tat = tat + interval
if ARGV[3] == '2' then
  new_tat = math.min(new_tat, now + tonumber(ARGV[4]))
else
  local allow_at = new_tat - window
  if allow_at > now then
    return {0, allow_at - now}
  end
  if ARGV[3] == '0' then return {1, 0} end
end
redis.call('SET', KEYS[1], string.format('%.0f', new_tat), 'PX', math.ceil((new_tat - now) / 1000) + 1)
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
	return r.decide(ctx, key, l, modeAllow)
}

// Peek implements Limiter.
func (r *Redis) Peek(ctx context.Context, key string, l Limit) (Decision, error) {
	return r.decide(ctx, key, l, modePeek)
}

// Charge implements Limiter.
func (r *Redis) Charge(ctx context.Context, key string, l Limit) error {
	_, err := r.decide(ctx, key, l, modeCharge)
	return err
}

func (r *Redis) decide(ctx context.Context, key string, l Limit, md mode) (Decision, error) {
	if !l.Valid() {
		return Decision{}, errInvalid
	}
	interval := l.interval().Microseconds()
	window := interval * int64(l.Burst)
	res, err := gcraScript.Run(ctx, r.rdb, []string{r.prefix + key}, interval, window, int(md), window*debtWindows).Int64Slice()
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
// If the caller's own context ends, that is not a Redis failure: its error is returned
// and nothing falls back. OnErr sees every primary failure; it should throttle its logging.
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

// Charge implements Limiter.
func (f *Fallback) Charge(ctx context.Context, key string, l Limit) error {
	_, err := f.call(ctx, key, l, func(lim Limiter, ctx context.Context, key string, l Limit) (Decision, error) {
		return Decision{}, lim.Charge(ctx, key, l)
	})
	return err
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
	if ctx.Err() != nil {
		return Decision{}, ctx.Err()
	}
	if f.OnErr != nil {
		f.OnErr(err)
	}
	return op(f.Secondary, ctx, key, l)
}
