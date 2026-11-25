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
// A send first Claims its key for a short in-flight time, so two jobs naming the same
// device cannot send at once. A sent (or finally failed) device is Confirmed for a day;
// a send to retry is Released. If a worker dies mid-send the claim lapses and the
// redelivered job sends again: a rare duplicate, never a loss.
type Deduper interface {
	Claim(ctx context.Context, key string, ttl time.Duration) (bool, error)
	Confirm(ctx context.Context, key string, ttl time.Duration) error
	Release(ctx context.Context, key string) error
}

// RedisDeduper keeps keys in Redis, shared by every worker.
type RedisDeduper struct {
	rdb    redis.UniversalClient
	prefix string
}

// NewRedisDeduper returns a Deduper storing keys under prefix.
func NewRedisDeduper(rdb redis.UniversalClient, prefix string) *RedisDeduper {
	return &RedisDeduper{rdb: rdb, prefix: prefix}
}

// Claim implements Deduper.
func (r *RedisDeduper) Claim(ctx context.Context, key string, ttl time.Duration) (bool, error) {
	return r.rdb.SetNX(ctx, r.prefix+key, "1", ttl).Result()
}

// Confirm implements Deduper.
func (r *RedisDeduper) Confirm(ctx context.Context, key string, ttl time.Duration) error {
	return r.rdb.Set(ctx, r.prefix+key, "2", ttl).Err()
}

// Release implements Deduper.
func (r *RedisDeduper) Release(ctx context.Context, key string) error {
	return r.rdb.Del(ctx, r.prefix+key).Err()
}

// MemoryDeduper is a Deduper for one process (the memory queue). It holds at most max
// keys; when full it drops expired ones, then the oldest-expiring tenth.
type MemoryDeduper struct {
	mu   sync.Mutex
	max  int
	keys map[string]time.Time
	now  func() time.Time
}

// NewMemoryDeduper returns a MemoryDeduper holding at most max keys.
func NewMemoryDeduper(max int) *MemoryDeduper {
	return &MemoryDeduper{max: max, keys: map[string]time.Time{}, now: time.Now}
}

// Claim implements Deduper.
func (m *MemoryDeduper) Claim(_ context.Context, key string, ttl time.Duration) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	if exp, ok := m.keys[key]; ok && now.Before(exp) {
		return false, nil
	}
	m.set(key, now.Add(ttl))
	return true, nil
}

// Confirm implements Deduper.
func (m *MemoryDeduper) Confirm(_ context.Context, key string, ttl time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.set(key, m.now().Add(ttl))
	return nil
}

// Release implements Deduper.
func (m *MemoryDeduper) Release(_ context.Context, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.keys, key)
	return nil
}

func (m *MemoryDeduper) set(key string, exp time.Time) {
	if _, ok := m.keys[key]; !ok && len(m.keys) >= m.max {
		now := m.now()
		for k, e := range m.keys {
			if !now.Before(e) {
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
	m.keys[key] = exp
}
