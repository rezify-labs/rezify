// Package realtime tells connected apps that a subscriber's in-app inbox changed
// (inbox design, section 5). A Bus carries "these subscribers changed" between processes;
// a Hub holds this process's streams and sends each a fresh unread count.
//
// Everything here is a hint: a lost message costs freshness, never an item, because the
// app reads its inbox from the API.
package realtime

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

// Bus carries changes from the processes that make them to those with streams.
type Bus interface {
	// Publish announces that the inboxes of subs changed. It is called after the change
	// is committed.
	Publish(ctx context.Context, env uuid.UUID, subs []uuid.UUID) error
	// Listen calls onChange for every announcement until ctx ends, and onGap whenever
	// announcements may have been missed. Both must return quickly.
	Listen(ctx context.Context, onChange func(env uuid.UUID, subs []uuid.UUID), onGap func()) error
}

// Memory is a Bus inside one process, for the memory queue.
type Memory struct {
	mu        sync.RWMutex
	listeners map[*func(uuid.UUID, []uuid.UUID)]struct{}
}

// NewMemory returns an in-process bus.
func NewMemory() *Memory {
	return &Memory{listeners: map[*func(uuid.UUID, []uuid.UUID)]struct{}{}}
}

// Publish implements Bus.
func (m *Memory) Publish(_ context.Context, env uuid.UUID, subs []uuid.UUID) error {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for f := range m.listeners {
		(*f)(env, subs)
	}
	return nil
}

// Listen implements Bus.
func (m *Memory) Listen(ctx context.Context, onChange func(uuid.UUID, []uuid.UUID), _ func()) error {
	m.mu.Lock()
	m.listeners[&onChange] = struct{}{}
	m.mu.Unlock()
	<-ctx.Done()
	m.mu.Lock()
	delete(m.listeners, &onChange)
	m.mu.Unlock()
	return nil
}

// maxPerMessage is the most subscribers in one message: 16 KB.
const maxPerMessage = 1000

// publishTimeout bounds a publish whatever the caller's deadline: it is only a hint.
const publishTimeout = 500 * time.Millisecond

// subscribeTimeout is how long the first subscription may take. A var for tests.
var subscribeTimeout = 10 * time.Second

// Redis is a Bus over Redis pub/sub. Every process with streams hears every message and
// drops the subscribers it does not hold, so one channel is enough.
type Redis struct {
	rdb     *redis.Client
	channel string
}

// NewRedis uses rdb, which should have short timeouts and ContextTimeoutEnabled.
// Channels are not scoped to a Redis database, so its number is part of the name.
func NewRedis(rdb *redis.Client, prefix string) *Redis {
	return &Redis{rdb: rdb, channel: prefix + strconv.Itoa(rdb.Options().DB) + ":inbox"}
}

// Publish implements Bus.
func (r *Redis) Publish(ctx context.Context, env uuid.UUID, subs []uuid.UUID) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), publishTimeout)
	defer cancel()
	for c := range slices.Chunk(subs, maxPerMessage) {
		if err := r.rdb.Publish(ctx, r.channel, encode(env, c)).Err(); err != nil {
			return err
		}
	}
	return nil
}

// Listen implements Bus. go-redis reconnects and subscribes again by itself; each
// subscription after the first means messages may have been lost.
func (r *Redis) Listen(ctx context.Context, onChange func(uuid.UUID, []uuid.UUID), onGap func()) error {
	ps := r.rdb.Subscribe(ctx, r.channel)
	defer func() { _ = ps.Close() }()
	ch := ps.ChannelWithSubscriptions(redis.WithChannelSize(1000))
	// go-redis tries forever and silently, also when the Redis user may not use the channel.
	first := time.NewTimer(subscribeTimeout)
	defer first.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-first.C:
			return errors.New("realtime: Redis did not accept the subscription; is it reachable, and may its user use the channel " + r.channel + "?")
		case m, ok := <-ch:
			if !ok {
				return errors.New("realtime: subscription closed")
			}
			switch m := m.(type) {
			case *redis.Subscription:
				first.Stop()
				onGap()
			case *redis.Message:
				if env, subs, ok := decode(m.Payload); ok {
					onChange(env, subs)
				}
			}
		}
	}
}

// encode is a version byte, the environment and the subscribers, 16 bytes each.
func encode(env uuid.UUID, subs []uuid.UUID) []byte {
	b := make([]byte, 1, 17+16*len(subs))
	b[0] = 1
	b = append(b, env[:]...)
	for _, s := range subs {
		b = append(b, s[:]...)
	}
	return b
}

func decode(s string) (uuid.UUID, []uuid.UUID, bool) {
	if len(s) < 17 || s[0] != 1 || (len(s)-17)%16 != 0 || len(s) > 17+16*maxPerMessage {
		return uuid.Nil, nil, false
	}
	var env uuid.UUID
	copy(env[:], s[1:17])
	subs := make([]uuid.UUID, 0, (len(s)-17)/16)
	for rest := s[17:]; rest != ""; rest = rest[16:] {
		var id uuid.UUID
		copy(id[:], rest)
		subs = append(subs, id)
	}
	return env, subs, true
}
