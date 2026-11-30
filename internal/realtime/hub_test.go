package realtime

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
)

var quiet = slog.New(slog.DiscardHandler)

type counts struct {
	mu      sync.Mutex
	n       map[uuid.UUID]int32
	queries int
	most    int
	fail    int
}

func (c *counts) count(_ context.Context, _ uuid.UUID, subs []uuid.UUID) (map[uuid.UUID]int32, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.queries++
	c.most = max(c.most, len(subs))
	if c.fail > 0 {
		c.fail--
		return nil, errors.New("down")
	}
	out := map[uuid.UUID]int32{}
	for _, s := range subs {
		out[s] = c.n[s]
	}
	return out, nil
}

func (c *counts) set(s uuid.UUID, n int32) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.n == nil {
		c.n = map[uuid.UUID]int32{}
	}
	c.n[s] = n
}

func startHub(t *testing.T, o HubOptions) (*Hub, *Memory, *counts) {
	t.Helper()
	c := &counts{}
	o.Count, o.Log = c.count, quiet
	if o.Gather == 0 {
		o.Gather = time.Millisecond
	}
	if o.Interval == 0 {
		o.Interval = 10 * time.Millisecond
	}
	h, b := NewHub(o), NewMemory()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = h.Run(ctx, b) }()
	t.Cleanup(func() { cancel(); <-done })
	return h, b, c
}

// next waits for a stream's event as the HTTP handler does.
func next(t *testing.T, s *Stream) int32 {
	t.Helper()
	end := time.After(10 * time.Second)
	for {
		select {
		case <-s.Ready():
		case <-end:
			t.Fatal("no event")
		}
		for {
			n, wait, ok := s.Take()
			if !ok {
				break
			}
			if wait == 0 {
				return n
			}
			time.Sleep(wait)
		}
	}
}

func open(t *testing.T, h *Hub, env uuid.UUID, ext, ip string) *Stream {
	t.Helper()
	s, err := h.Open(env, ext, ip, true)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestHubSendsFreshCounts(t *testing.T) {
	h, b, c := startHub(t, HubOptions{})
	env, alice, bob := uuid.New(), uuid.New(), uuid.New()
	c.set(alice, 2)
	a1, a2, bs := open(t, h, env, "alice", "1"), open(t, h, env, "alice", "2"), open(t, h, env, "bob", "1")
	a1.Identify(alice)
	a2.Identify(alice)
	bs.Identify(bob)
	if next(t, a1) != 2 || next(t, a2) != 2 || next(t, bs) != 0 {
		t.Fatal("first events do not carry the counts")
	}
	time.Sleep(50 * time.Millisecond) // both identifications' rounds are over
	for _, s := range []*Stream{a1, a2, bs} {
		select {
		case <-s.Ready():
			s.Take()
		default:
		}
	}
	c.set(alice, 3)
	_ = b.Publish(context.Background(), uuid.New(), []uuid.UUID{bob}) // another environment's
	_ = b.Publish(context.Background(), env, []uuid.UUID{alice, uuid.New()})
	if next(t, a1) != 3 || next(t, a2) != 3 {
		t.Fatal("a change did not reach both devices")
	}
	select {
	case <-bs.Ready():
		t.Error("bob heard of a change that is not his")
	case <-time.After(50 * time.Millisecond):
	}
	h.ChangedAll()
	next(t, bs)
}

// 3,000 connected subscribers of one broadcast are counted in chunks, not one by one, and
// hear it spread over time, not at once.
func TestHubCountsInBulkAndSpreads(t *testing.T) {
	h, b, c := startHub(t, HubOptions{PerSecond: 3000, Gather: 20 * time.Millisecond})
	env := uuid.New()
	ids := make([]uuid.UUID, 3000)
	var waits, total atomic.Int64
	streams := make([]*Stream, len(ids))
	for i := range ids {
		ids[i] = uuid.New()
		streams[i] = open(t, h, env, ids[i].String(), ids[i].String())
		streams[i].u.id = ids[i]
		h.byID[subKey{env, ids[i]}] = streams[i].u
	}
	for c := 0; c < len(ids); c += 1000 {
		_ = b.Publish(context.Background(), env, ids[c:c+1000])
	}
	start := time.Now()
	var wg sync.WaitGroup
	for _, s := range streams {
		wg.Go(func() {
			next(t, s)
			total.Add(1)
			waits.Add(int64(time.Since(start)))
		})
	}
	wg.Wait()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.queries > 12 || c.most > countChunk {
		t.Errorf("%d queries of at most %d", c.queries, c.most)
	}
	if avg := time.Duration(waits.Load() / total.Load()); avg < 200*time.Millisecond {
		t.Errorf("events came %v after the broadcast on average: not spread", avg)
	}
}

func TestHubCoalesces(t *testing.T) {
	h, b, c := startHub(t, HubOptions{Interval: 200 * time.Millisecond})
	env, sub := uuid.New(), uuid.New()
	s := open(t, h, env, "a", "1")
	s.Identify(sub)
	next(t, s)
	start, events := time.Now(), 0
	stop := time.After(time.Second)
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for n := int32(1); ; n++ {
		select {
		case <-tick.C:
			c.set(sub, n)
			_ = b.Publish(context.Background(), env, []uuid.UUID{sub})
			continue
		case <-s.Ready():
			if _, w, ok := s.Take(); ok && w == 0 {
				events++
			}
			continue
		case <-stop:
		}
		break
	}
	if events < 2 || events > 7 {
		t.Errorf("%d events in %v", events, time.Since(start))
	}
}

func TestHubTriesFailedCountsAgain(t *testing.T) {
	h, _, c := startHub(t, HubOptions{})
	c.fail = 2
	s := open(t, h, uuid.New(), "a", "1")
	id := uuid.New()
	c.set(id, 7)
	s.Identify(id)
	if n := next(t, s); n != 7 {
		t.Errorf("unread %d", n)
	}
}

func TestHubLimits(t *testing.T) {
	h := NewHub(HubOptions{MaxStreams: 6, MaxPerIP: 3, MaxPerUser: 2, MaxUnverified: 1})
	env := uuid.New()
	a1, a2 := open(t, h, env, "a", "1"), open(t, h, env, "a", "1")
	a3 := open(t, h, env, "a", "1") // the oldest makes room
	select {
	case <-a1.Done():
	default:
		t.Fatal("the oldest stream is still open")
	}
	if !errors.Is(a1.Err(), ErrReplaced) || a2.Err() != nil {
		t.Errorf("errors %v, %v", a1.Err(), a2.Err())
	}
	open(t, h, env, "b", "1")
	if _, err := h.Open(env, "c", "1", true); !errors.Is(err, ErrPerIP) {
		t.Errorf("fourth of an address: %v", err)
	}
	open(t, h, env, "a", "1") // replaces one of the same address
	if _, err := h.Open(env, "c", "2", false); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Open(env, "d", "2", false); !errors.Is(err, ErrFull) {
		t.Errorf("second unverified: %v", err)
	}
	open(t, h, env, "d", "2")
	open(t, h, env, "e", "2")
	if _, err := h.Open(env, "f", "3", true); !errors.Is(err, ErrFull) {
		t.Errorf("beyond the ceiling: %v", err)
	}
	a1.Close() // a second close frees nothing twice
	a3.Close()
	if n := h.Streams(); n != 5 {
		t.Errorf("%d streams, want 5", n)
	}
	h.Close()
	if _, err := h.Open(env, "z", "9", true); !errors.Is(err, ErrClosed) {
		t.Errorf("after close: %v", err)
	}
	if h.total != 0 || h.unverified != 0 || len(h.perIP) != 0 || len(h.users) != 0 || len(h.byID) != 0 || len(h.dirty) != 0 {
		t.Errorf("left behind: %+v", h)
	}
}

// Opening, changing and closing at once leaves nothing behind.
func TestHubConcurrentUse(t *testing.T) {
	h, b, _ := startHub(t, HubOptions{MaxPerUser: 2})
	env, ids := uuid.New(), []uuid.UUID{uuid.New(), uuid.New(), uuid.New()}
	var wg sync.WaitGroup
	for g := range 12 {
		wg.Go(func() {
			for range 200 {
				id := ids[g%3]
				s, err := h.Open(env, id.String(), "1", true)
				if err != nil {
					t.Error(err)
					return
				}
				s.Identify(id)
				_ = b.Publish(context.Background(), env, ids)
				s.Take()
				s.Close()
			}
		})
	}
	wg.Wait()
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.total != 0 || len(h.users) != 0 || len(h.byID) != 0 || len(h.perIP) != 0 {
		t.Errorf("left behind: %d streams, %d users, %d ids", h.total, len(h.users), len(h.byID))
	}
}

// Rounds that overlap share the rate, and one user's change does not wait for them.
func TestHubSpreadsAcrossRounds(t *testing.T) {
	h, b, _ := startHub(t, HubOptions{PerSecond: 1000, Interval: 50 * time.Millisecond, MaxPerIP: 10_000})
	env := uuid.New()
	var mu sync.Mutex
	var at []time.Duration
	start := time.Now()
	var wg sync.WaitGroup
	for range 3 {
		ids := make([]uuid.UUID, 1000)
		for i := range ids {
			ids[i] = uuid.New()
			s := open(t, h, env, ids[i].String(), "1")
			h.mu.Lock()
			s.u.id = ids[i]
			h.byID[subKey{env, ids[i]}] = s.u
			h.mu.Unlock()
			wg.Go(func() {
				next(t, s)
				mu.Lock()
				defer mu.Unlock()
				at = append(at, time.Since(start))
			})
		}
		_ = b.Publish(context.Background(), env, ids)
		time.Sleep(100 * time.Millisecond)
	}
	one := open(t, h, env, "one", "1")
	asked := time.Now()
	one.Identify(uuid.New())
	next(t, one)
	if d := time.Since(asked); d > time.Second {
		t.Errorf("a newly opened app waited %v for a broadcast", d)
	}
	wg.Wait()
	for from := time.Duration(0); from < 3*time.Second; from += 500 * time.Millisecond {
		n := 0
		for _, d := range at {
			if d >= from && d < from+500*time.Millisecond {
				n++
			}
		}
		if n > 750 { // 500 due; rand and scheduling
			t.Errorf("%d events in the half second from %v", n, from)
		}
	}
}
