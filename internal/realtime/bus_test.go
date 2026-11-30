package realtime

import (
	"context"
	"flag"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	tcredis "github.com/testcontainers/testcontainers-go/modules/redis"
)

const redisImage = "redis:7.4-alpine@sha256:7f7d30b7fdd09467bac58198a1f166dd69789d348d4fe859cccb20e0cf287fbe"

var client *redis.Client

func TestMain(m *testing.M) {
	flag.Parse()
	if testing.Short() {
		os.Exit(m.Run())
	}
	ctx := context.Background()
	ctr, err := tcredis.Run(ctx, redisImage)
	if err != nil {
		panic("start redis container: " + err.Error())
	}
	url, err := ctr.ConnectionString(ctx)
	if err != nil {
		panic(err)
	}
	opts, err := redis.ParseURL(url)
	if err != nil {
		panic(err)
	}
	client = redis.NewClient(opts)
	code := m.Run()
	_ = client.Close()
	_ = ctr.Terminate(ctx)
	os.Exit(code)
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("never happened: %s", what)
}

type heard struct {
	mu   sync.Mutex
	subs map[uuid.UUID]uuid.UUID // subscriber to environment
	gaps atomic.Int32
}

func (h *heard) change(env uuid.UUID, subs []uuid.UUID) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, s := range subs {
		h.subs[s] = env
	}
}

func (h *heard) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.subs)
}

func listen(t *testing.T, b Bus) *heard {
	t.Helper()
	h := &heard{subs: map[uuid.UUID]uuid.UUID{}}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = b.Listen(ctx, h.change, func() { h.gaps.Add(1) }) }()
	t.Cleanup(func() { cancel(); <-done })
	return h
}

func TestMemoryBus(t *testing.T) {
	b := NewMemory()
	one, two := listen(t, b), listen(t, b)
	env, s := uuid.New(), uuid.New()
	eventually(t, "both hear it", func() bool {
		_ = b.Publish(context.Background(), env, []uuid.UUID{s})
		return one.count() == 1 && two.count() == 1
	})
}

func TestRedisBusCarriesBigBatches(t *testing.T) {
	if testing.Short() {
		t.Skip("needs Redis")
	}
	b := NewRedis(client, "t-big:")
	h := listen(t, b)
	eventually(t, "subscribed", func() bool { return h.gaps.Load() > 0 })
	env := uuid.New()
	subs := make([]uuid.UUID, 2*maxPerMessage+1)
	for i := range subs {
		subs[i] = uuid.New()
	}
	if err := b.Publish(context.Background(), env, subs); err != nil {
		t.Fatal(err)
	}
	eventually(t, "all heard", func() bool { return h.count() == len(subs) })
	for s, e := range h.subs {
		if e != env {
			t.Fatalf("%s came with environment %s", s, e)
		}
	}
	// Another Redis database on the same server shares pub/sub: the name keeps them apart.
	opts := *client.Options()
	opts.DB = 3
	other := redis.NewClient(&opts)
	defer func() { _ = other.Close() }()
	_ = NewRedis(other, "t-big:").Publish(context.Background(), env, []uuid.UUID{uuid.New()})
	// Junk is ignored.
	client.Publish(context.Background(), b.channel, "junk")
	_ = b.Publish(context.Background(), env, []uuid.UUID{subs[0]})
	time.Sleep(200 * time.Millisecond)
	if n := h.count(); n != len(subs) {
		t.Errorf("heard %d subscribers, want %d", n, len(subs))
	}
}

// A dropped connection is a gap: messages sent meanwhile are lost.
func TestRedisBusReportsGaps(t *testing.T) {
	if testing.Short() {
		t.Skip("needs Redis")
	}
	b := NewRedis(client, "t-gap:")
	h := listen(t, b)
	eventually(t, "subscribed", func() bool { return h.gaps.Load() == 1 })
	if err := client.ClientKillByFilter(context.Background(), "TYPE", "pubsub").Err(); err != nil {
		t.Fatal(err)
	}
	eventually(t, "gap reported", func() bool { return h.gaps.Load() > 1 })
	eventually(t, "heard again", func() bool {
		_ = b.Publish(context.Background(), uuid.New(), []uuid.UUID{uuid.New()})
		return h.count() > 0
	})
}

func TestDecodeRefusesMalformed(t *testing.T) {
	ok := string(encode(uuid.New(), []uuid.UUID{uuid.New()}))
	for _, s := range []string{"", "\x01", ok[:len(ok)-1], "\x02" + ok[1:], ok + "x", string(encode(uuid.New(), make([]uuid.UUID, maxPerMessage+1)))} {
		if _, _, good := decode(s); good {
			t.Errorf("accepted %d bytes", len(s))
		}
	}
	if _, subs, good := decode(ok); !good || len(subs) != 1 {
		t.Error("refused a good message")
	}
}

// A Redis user that may not use the channel is an error, not silence.
func TestRedisBusWithoutPermission(t *testing.T) {
	if testing.Short() {
		t.Skip("needs Redis")
	}
	old := subscribeTimeout
	subscribeTimeout = 500 * time.Millisecond
	defer func() { subscribeTimeout = old }()
	ctx := context.Background()
	if err := client.Do(ctx, "ACL", "SETUSER", "nochan", "on", ">p", "~*", "resetchannels", "+@all").Err(); err != nil {
		t.Fatal(err)
	}
	opts := *client.Options()
	opts.Username, opts.Password = "nochan", "p"
	rdb := redis.NewClient(&opts)
	defer func() { _ = rdb.Close() }()
	if err := NewRedis(rdb, "t-acl:").Listen(ctx, func(uuid.UUID, []uuid.UUID) {}, func() {}); err == nil {
		t.Error("no error")
	}
}
