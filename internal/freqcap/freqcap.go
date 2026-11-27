// Package freqcap enforces frequency caps (spec 5.4 step 3): at most Count sends of a
// category to one subscriber in any Window. Each subscriber's recent capped sends are
// kept as a log of notification ids, so the cap is exact over a sliding window, and a
// notification delivered twice is recognised instead of counted twice. Two
// implementations share one contract (freqcaptest): Redis for several workers, memory
// for one process.
package freqcap

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

// Cap allows Count sends in any Window.
type Cap struct {
	Count  int
	Window time.Duration
}

// Bounds. A subscriber's log keeps the newest MaxCount entries, which is all any cap
// needs to decide; a log idle for its category's longest window expires. One call decides at most
// MaxSubscribers (a device page's worth).
const (
	MaxCount       = 100
	MaxWindow      = 7 * 24 * time.Hour
	MaxSubscribers = 2000
)

// Valid reports whether the cap can be enforced. The API's own bounds are narrower
// (a window of at least a minute); shorter windows exist for tests.
func (c Cap) Valid() bool {
	return c.Count >= 1 && c.Count <= MaxCount && c.Window >= time.Millisecond && c.Window <= MaxWindow
}

// Key names what is counted: one notification of a category in an environment.
type Key struct {
	Env          uuid.UUID
	Category     string
	Notification uuid.UUID
}

// Capper decides which subscribers may receive a capped notification.
type Capper interface {
	// Admit records the notification for every subscriber under the cap and returns
	// those at it, in the order given. A subscriber already holding the notification is
	// admitted again and nothing is added, so a redelivered batch decides the same way.
	Admit(ctx context.Context, k Key, c Cap, subs []uuid.UUID) (refused []uuid.UUID, err error)
}

var errInvalid = errors.New("freqcap: count must be 1 to 100 and the window at most 7 days")

func check(c Cap, subs []uuid.UUID) error {
	if !c.Valid() {
		return errInvalid
	}
	if len(subs) > MaxSubscribers {
		return fmt.Errorf("freqcap: at most %d subscribers per call", MaxSubscribers)
	}
	return nil
}

// key is compact: a counter exists for every subscriber who received a capped send.
// The env and subscriber ids are fixed-length raw bytes, and the "s:" and "w:" tags keep
// these keys apart from longestKey's, so no key can be read two ways.
func key(prefix string, env uuid.UUID, category string, sub uuid.UUID) string {
	return prefix + "s:" + string(env[:]) + category + ":" + string(sub[:])
}

// longestKey holds the longest window any capped workflow of the category has used. A
// subscriber's log is kept at least that long after each write, so a send counted under
// a short window is still there for a longer one. It never expires and only grows: one
// small key per category, and keeping logs too long costs memory, never correctness.
func longestKey(prefix string, env uuid.UUID, category string) string {
	return prefix + "w:" + string(env[:]) + category
}

// admitScript decides every subscriber of one call atomically, on Redis's clock.
// KEYS: 1 the category's longest window, then one per subscriber. ARGV: 1 notification
// id, 2 count, 3 window (ms), 4 entries kept. Returns the positions of the refused
// subscribers, from 1. A new key (the common case) costs three calls. Entries older than
// every window are never counted and the newest 100 are kept, so no age trim is needed.
var admitScript = redis.NewScript(`
local t = redis.call('TIME')
local now = tonumber(t[1]) * 1000 + math.floor(tonumber(t[2]) / 1000)
local member, count, window = ARGV[1], tonumber(ARGV[2]), tonumber(ARGV[3])
local since = string.format('(%d', now - window)
local keep = tonumber(ARGV[4])
local longest = tonumber(redis.call('GET', KEYS[1]) or 0)
if window > longest then
  longest = window
  redis.call('SET', KEYS[1], string.format('%d', longest))
end
local refused = {}
for i = 2, #KEYS do
  local k = KEYS[i]
  local n = redis.call('ZCARD', k)
  if n == 0 then
    redis.call('ZADD', k, now, member)
    redis.call('PEXPIRE', k, longest)
  elseif not redis.call('ZSCORE', k, member) then
    if redis.call('ZCOUNT', k, since, '+inf') >= count then
      refused[#refused + 1] = i - 1
    else
      redis.call('ZADD', k, now, member)
      if n >= keep then redis.call('ZREMRANGEBYRANK', k, 0, -(keep + 1)) end
      if redis.call('PTTL', k) < longest then redis.call('PEXPIRE', k, longest) end
    end
  end
end
return refused
`)

// Redis is a Capper shared by every worker. One call is one script run, whatever the
// number of subscribers.
type Redis struct {
	rdb    redis.UniversalClient
	prefix string
}

// NewRedis returns a Capper storing counters under prefix.
func NewRedis(rdb redis.UniversalClient, prefix string) *Redis {
	return &Redis{rdb: rdb, prefix: prefix}
}

// Admit implements Capper.
func (r *Redis) Admit(ctx context.Context, k Key, c Cap, subs []uuid.UUID) ([]uuid.UUID, error) {
	if err := check(c, subs); err != nil || len(subs) == 0 {
		return nil, err
	}
	keys := make([]string, 1, len(subs)+1)
	keys[0] = longestKey(r.prefix, k.Env, k.Category)
	for _, s := range subs {
		keys = append(keys, key(r.prefix, k.Env, k.Category, s))
	}
	pos, err := admitScript.Run(ctx, r.rdb, keys, string(k.Notification[:]), c.Count, c.Window.Milliseconds(), MaxCount).Int64Slice()
	if err != nil {
		return nil, err
	}
	var refused []uuid.UUID
	for _, p := range pos {
		if p < 1 || int(p) > len(subs) {
			return nil, errors.New("freqcap: unexpected reply from Redis")
		}
		refused = append(refused, subs[p-1])
	}
	return refused, nil
}

// Memory is a Capper for one process (the memory queue). It holds at most max
// counters; when full it drops expired ones, then an arbitrary tenth.
type Memory struct {
	mu   sync.Mutex
	max  int
	logs map[string]*sendLog
	// longest window per category, as longestKey on Redis; one entry per category.
	longest map[string]time.Duration
	now     func() time.Time
}

type sendLog struct {
	sends   []send // oldest first
	expires time.Time
}

type send struct {
	notification uuid.UUID
	at           time.Time
}

// NewMemory returns a Memory holding at most max counters.
func NewMemory(max int) *Memory {
	return &Memory{max: max, logs: map[string]*sendLog{}, longest: map[string]time.Duration{}, now: time.Now}
}

// Admit implements Capper.
func (m *Memory) Admit(_ context.Context, k Key, c Cap, subs []uuid.UUID) ([]uuid.UUID, error) {
	if err := check(c, subs); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	lk := longestKey("", k.Env, k.Category)
	longest := max(m.longest[lk], c.Window)
	m.longest[lk] = longest
	var refused []uuid.UUID
	for _, s := range subs {
		kk := key("", k.Env, k.Category, s)
		l := m.logs[kk]
		if l != nil && !now.Before(l.expires) {
			l = nil
		}
		if l != nil && l.has(k.Notification) {
			continue
		}
		if l == nil {
			l = &sendLog{}
		}
		l.trim(now.Add(-MaxWindow))
		if l.since(now.Add(-c.Window)) >= c.Count {
			refused = append(refused, s)
			continue
		}
		l.sends = append(l.sends, send{notification: k.Notification, at: now})
		if len(l.sends) > MaxCount {
			l.sends = l.sends[len(l.sends)-MaxCount:]
		}
		if e := now.Add(longest); e.After(l.expires) {
			l.expires = e
		}
		m.put(kk, l, now)
	}
	return refused, nil
}

func (l *sendLog) has(n uuid.UUID) bool {
	for _, s := range l.sends {
		if s.notification == n {
			return true
		}
	}
	return false
}

// trim drops sends at or before oldest.
func (l *sendLog) trim(oldest time.Time) {
	i := 0
	for i < len(l.sends) && !l.sends[i].at.After(oldest) {
		i++
	}
	l.sends = l.sends[i:]
}

// since counts sends after t.
func (l *sendLog) since(t time.Time) int {
	n := 0
	for _, s := range l.sends {
		if s.at.After(t) {
			n++
		}
	}
	return n
}

func (m *Memory) put(k string, l *sendLog, now time.Time) {
	if _, ok := m.logs[k]; !ok && len(m.logs) >= m.max {
		for kk, old := range m.logs {
			if !now.Before(old.expires) {
				delete(m.logs, kk)
			}
		}
		for kk := range m.logs { // map order is unspecified; a tenth goes
			if len(m.logs) < m.max-m.max/10 {
				break
			}
			delete(m.logs, kk)
		}
	}
	m.logs[k] = l
}

// Len reports how many counters Memory holds.
func (m *Memory) Len() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.logs)
}
