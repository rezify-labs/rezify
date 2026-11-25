package deliver

import (
	"context"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
)

// Deduper remembers which devices a notification was already sent to (spec 5.5), so a
// delivery job that arrives twice does not send twice.
//
// A send first Claims its key for a short in-flight time under its owner (the queue job),
// so two jobs naming the same device cannot send at once, while the same job, delivered
// again after a timeout or a crash, can take its own claims back instead of skipping
// those devices for good. A sent (or finally failed) device is Confirmed for a day, and
// no owner can claim it then; a send to retry is Released by its owner.
type Deduper interface {
	Claim(ctx context.Context, key, owner string, ttl time.Duration) (bool, error)
	Confirm(ctx context.Context, key string, ttl time.Duration) error
	Release(ctx context.Context, key, owner string) error
}

// confirmed is the value of a key whose device is done; owners are job ids, never this.
const confirmed = "\x00done"

// RedisDeduper keeps keys in Redis, shared by every worker.
type RedisDeduper struct {
	rdb    redis.UniversalClient
	prefix string
}

// NewRedisDeduper returns a Deduper storing keys under prefix.
func NewRedisDeduper(rdb redis.UniversalClient, prefix string) *RedisDeduper {
	return &RedisDeduper{rdb: rdb, prefix: prefix}
}

var claimScript = redis.NewScript(`
local v = redis.call('GET', KEYS[1])
if not v then
  redis.call('SET', KEYS[1], ARGV[1], 'PX', ARGV[2])
  return 1
end
if v == ARGV[1] then
  redis.call('PEXPIRE', KEYS[1], ARGV[2])
  return 1
end
return 0
`)

var releaseScript = redis.NewScript(`
if redis.call('GET', KEYS[1]) == ARGV[1] then redis.call('DEL', KEYS[1]) end
return 0
`)

// Claim implements Deduper.
func (r *RedisDeduper) Claim(ctx context.Context, key, owner string, ttl time.Duration) (bool, error) {
	n, err := claimScript.Run(ctx, r.rdb, []string{r.prefix + key}, owner, ttl.Milliseconds()).Int()
	return n == 1, err
}

// Confirm implements Deduper.
func (r *RedisDeduper) Confirm(ctx context.Context, key string, ttl time.Duration) error {
	return r.rdb.Set(ctx, r.prefix+key, confirmed, ttl).Err()
}

// Release implements Deduper.
func (r *RedisDeduper) Release(ctx context.Context, key, owner string) error {
	return releaseScript.Run(ctx, r.rdb, []string{r.prefix + key}, owner).Err()
}

// MemoryDeduper is a Deduper for one process (the memory queue). It holds at most max
// keys; when full it drops expired ones, then the oldest-expiring tenth.
type MemoryDeduper struct {
	mu   sync.Mutex
	max  int
	keys map[string]entry
	now  func() time.Time
}

type entry struct {
	owner   string
	expires time.Time
}

// NewMemoryDeduper returns a MemoryDeduper holding at most max keys.
func NewMemoryDeduper(max int) *MemoryDeduper {
	return &MemoryDeduper{max: max, keys: map[string]entry{}, now: time.Now}
}

// Claim implements Deduper.
func (m *MemoryDeduper) Claim(_ context.Context, key, owner string, ttl time.Duration) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	if e, ok := m.keys[key]; ok && now.Before(e.expires) && e.owner != owner {
		return false, nil
	}
	m.set(key, entry{owner: owner, expires: now.Add(ttl)})
	return true, nil
}

// Confirm implements Deduper.
func (m *MemoryDeduper) Confirm(_ context.Context, key string, ttl time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.set(key, entry{owner: confirmed, expires: m.now().Add(ttl)})
	return nil
}

// Release implements Deduper.
func (m *MemoryDeduper) Release(_ context.Context, key, owner string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.keys[key].owner == owner {
		delete(m.keys, key)
	}
	return nil
}

func (m *MemoryDeduper) set(key string, e entry) {
	if _, ok := m.keys[key]; !ok && len(m.keys) >= m.max {
		now := m.now()
		for k, old := range m.keys {
			if !now.Before(old.expires) {
				delete(m.keys, k)
			}
		}
		for k := range m.keys { // map order is unspecified; a tenth goes
			if len(m.keys) < m.max-m.max/10 {
				break
			}
			delete(m.keys, k)
		}
	}
	m.keys[key] = e
}
