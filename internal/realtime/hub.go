package realtime

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"math/rand/v2"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"golang.org/x/sync/errgroup"
)

// Counter returns the unread counts of subscribers of one environment.
type Counter func(ctx context.Context, env uuid.UUID, subs []uuid.UUID) (map[uuid.UUID]int32, error)

// HubOptions configures a Hub. Zero values take the defaults shown.
type HubOptions struct {
	Count Counter
	Log   *slog.Logger

	MaxStreams    int           // 20,000 in this process: about 40 KB each
	MaxPerIP      int           // 1,000 per client address: offices and carriers share one
	MaxPerUser    int           // 5 per subscriber; the oldest makes room
	MaxUnverified int           // 1,000 from environments that do not verify identities
	Gather        time.Duration // 100ms: changes arriving together are counted together
	Interval      time.Duration // 1s at least between two events of one stream
	PerSecond     int           // 2,000 events started per second, so their reads are spread
	MaxSpread     time.Duration // 30s
}

func (o *HubOptions) defaults() {
	def := func(v *int, d int) {
		if *v < 1 {
			*v = d
		}
	}
	def(&o.MaxStreams, 20_000)
	def(&o.MaxPerIP, 1000)
	def(&o.MaxPerUser, 5)
	def(&o.MaxUnverified, 1000)
	def(&o.PerSecond, 2000)
	if o.Gather <= 0 {
		o.Gather = 100 * time.Millisecond
	}
	if o.Interval <= 0 {
		o.Interval = time.Second
	}
	if o.MaxSpread <= 0 {
		o.MaxSpread = 30 * time.Second
	}
}

// Why a stream was refused or ended.
var (
	ErrFull     = errors.New("realtime: too many streams on this server")
	ErrPerIP    = errors.New("realtime: too many streams from this address")
	ErrReplaced = errors.New("realtime: replaced by a newer stream of the same subscriber")
	ErrClosed   = errors.New("realtime: shutting down")
)

type userKey struct {
	env uuid.UUID
	ext string
}

type subKey struct{ env, id uuid.UUID }

// user is a subscriber with at least one stream here.
type user struct {
	key     userKey
	id      uuid.UUID // Nil until the subscriber exists
	streams []*Stream // oldest first
}

// Hub holds this process's streams.
type Hub struct {
	o HubOptions

	mu         sync.Mutex
	closed     bool
	total      int
	unverified int
	perIP      map[string]int
	users      map[userKey]*user
	byID       map[subKey]*user
	dirty      map[*user]bool // true: send soon, not spread with a broadcast
	nextFree   time.Time      // when the events given out so far have been sent
	wake       chan struct{}
	logged     throttle
}

// throttle lets one log line through every 10 seconds.
type throttle struct{ last atomic.Int64 }

func (t *throttle) ok() bool {
	now := time.Now().Unix()
	return t.last.Load()+10 <= now && t.last.Swap(now)+10 <= now
}

// NewHub returns an empty hub; Run sends its events.
func NewHub(o HubOptions) *Hub {
	o.defaults()
	return &Hub{
		o: o, perIP: map[string]int{}, users: map[userKey]*user{}, byID: map[subKey]*user{},
		dirty: map[*user]bool{}, wake: make(chan struct{}, 1),
	}
}

// Stream is one open connection. Its owner waits on Ready and Done.
type Stream struct {
	h        *Hub
	u        *user
	ip       string
	verified bool

	ready chan struct{}
	done  chan struct{}

	mu      sync.Mutex
	err     error
	pending bool
	unread  int32
	due     time.Time
	last    time.Time // when the last event was taken
}

// Open admits a stream for a subscriber, or says why not. Release it with Close.
func (h *Hub) Open(env uuid.UUID, externalID, ip string, verified bool) (*Stream, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	k := userKey{env, externalID}
	u := h.users[k]
	replace := u != nil && len(u.streams) >= h.o.MaxPerUser
	switch {
	case h.closed:
		return nil, ErrClosed
	case h.total >= h.o.MaxStreams && !replace, !verified && h.unverified >= h.o.MaxUnverified && !replace:
		return nil, ErrFull
	case h.perIP[ip] >= h.o.MaxPerIP && (!replace || u.streams[0].ip != ip):
		return nil, ErrPerIP
	}
	if replace {
		h.drop(u.streams[0], ErrReplaced)
	}
	if u == nil || len(u.streams) == 0 { // dropping the last stream forgets the user
		u = &user{key: k}
		h.users[k] = u
	}
	s := &Stream{h: h, u: u, ip: ip, verified: verified, ready: make(chan struct{}, 1), done: make(chan struct{})}
	u.streams = append(u.streams, s)
	h.total++
	h.perIP[ip]++
	if !verified {
		h.unverified++
	}
	return s, nil
}

// drop ends a stream. Called with h.mu held.
func (h *Hub) drop(s *Stream, why error) {
	i := slices.Index(s.u.streams, s)
	if i < 0 {
		return // already dropped
	}
	s.u.streams = slices.Delete(s.u.streams, i, i+1)
	h.total--
	if h.perIP[s.ip]--; h.perIP[s.ip] == 0 {
		delete(h.perIP, s.ip)
	}
	if !s.verified {
		h.unverified--
	}
	if len(s.u.streams) == 0 {
		delete(h.users, s.u.key)
		delete(h.dirty, s.u)
		if k := (subKey{s.u.key.env, s.u.id}); h.byID[k] == s.u {
			delete(h.byID, k)
		}
	}
	s.mu.Lock()
	s.err = why
	s.mu.Unlock()
	close(s.done)
}

// Close releases the stream.
func (s *Stream) Close() {
	s.h.mu.Lock()
	defer s.h.mu.Unlock()
	s.h.drop(s, ErrClosed)
}

// Done is closed when the hub ends the stream; Err then says why.
func (s *Stream) Done() <-chan struct{} { return s.done }

// Err is why the hub ended the stream.
func (s *Stream) Err() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

// Identify names the stream's subscriber and asks for a first event.
func (s *Stream) Identify(id uuid.UUID) {
	h := s.h
	h.mu.Lock()
	defer h.mu.Unlock()
	if slices.Index(s.u.streams, s) < 0 {
		return
	}
	k := subKey{s.u.key.env, id}
	if old := (subKey{s.u.key.env, s.u.id}); s.u.id != id && h.byID[old] == s.u {
		delete(h.byID, old)
	}
	s.u.id = id
	h.byID[k] = s.u
	h.mark(s.u, true)
}

// Empty sends a first event for a subscriber that does not exist yet.
func (s *Stream) Empty() { s.offer(0, time.Now().Add(s.h.o.Gather), 0) }

// Ready receives when an event is due; Take then returns it.
func (s *Stream) Ready() <-chan struct{} { return s.ready }

// Take returns the unread count to send, and how long to wait first. With a wait, call it
// again after it: a newer count may have replaced this one.
func (s *Stream) Take() (unread int32, wait time.Duration, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.pending {
		return 0, 0, false
	}
	now := time.Now()
	if w := s.due.Sub(now); w > 0 {
		return 0, w, true
	}
	s.pending, s.last = false, now
	return s.unread, 0, true
}

func (s *Stream) isPending() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pending
}

func (s *Stream) offer(unread int32, due time.Time, interval time.Duration) {
	s.mu.Lock()
	s.unread = unread
	if next := s.last.Add(interval); next.After(due) {
		due = next
	}
	if !s.pending || due.Before(s.due) {
		s.pending, s.due = true, due
	}
	s.mu.Unlock()
	select {
	case s.ready <- struct{}{}:
	default:
	}
}

// mark makes a user's count due. Called with h.mu held.
func (h *Hub) mark(u *user, soon bool) {
	h.dirty[u] = soon || h.dirty[u]
	select {
	case h.wake <- struct{}{}:
	default:
	}
}

// Changed marks subscribers whose inbox changed; those without a stream here are dropped.
func (h *Hub) Changed(env uuid.UUID, subs []uuid.UUID) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, id := range subs {
		if u := h.byID[subKey{env, id}]; u != nil {
			h.mark(u, len(subs) == 1)
		}
	}
}

// ChangedAll marks every connected subscriber: announcements may have been missed.
func (h *Hub) ChangedAll() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, u := range h.byID {
		h.mark(u, false)
	}
}

// Streams is how many streams are open.
func (h *Hub) Streams() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.total
}

// Close ends every stream and refuses new ones, so the HTTP server can shut down.
func (h *Hub) Close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.closed = true
	for _, u := range slices.Collect(maps.Values(h.users)) {
		for _, s := range slices.Clone(u.streams) {
			h.drop(s, ErrClosed)
		}
	}
}

// Run listens to the bus and sends events until ctx ends. A bus that fails is tried again.
func (h *Hub) Run(ctx context.Context, bus Bus) error {
	g, ctx := errgroup.WithContext(ctx)
	g.Go(func() error {
		for {
			err := bus.Listen(ctx, h.Changed, h.ChangedAll)
			if ctx.Err() != nil {
				return nil
			}
			h.o.Log.Error("realtime: bus stopped; listening again", "err", err)
			if !sleep(ctx, time.Second) {
				return nil
			}
		}
	})
	g.Go(func() error { h.flushLoop(ctx); return nil })
	return g.Wait()
}

func (h *Hub) flushLoop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-h.wake:
		}
		// Changes of one broadcast come together: wait a little, then at most one round
		// per interval, so a change after a quiet time shows at once.
		if !sleep(ctx, h.o.Gather) {
			return
		}
		start := time.Now()
		h.flush(ctx)
		if !sleep(ctx, h.o.Interval-time.Since(start)) {
			return
		}
	}
}

// countChunk and countParallel bound one round's queries.
const (
	countChunk    = 1000
	countParallel = 4
	countTimeout  = 10 * time.Second
	// maxSoon is how many users of a round skip the spreading: one user's change, or one
	// app opening, is not made to wait for a broadcast.
	maxSoon = 100
)

// window is the time a round's events are spread over.
type window struct{ start, end time.Time }

func (w window) pick() time.Time {
	d := w.end.Sub(w.start)
	if d < 50*time.Millisecond { // a handful of streams need no spreading
		return w.start
	}
	return w.start.Add(time.Duration(rand.Int64N(int64(d)))) //nolint:gosec // not a secret
}

// reserve takes a window for n events after those already given out, so rounds that
// overlap still keep to PerSecond, unless that would delay one beyond MaxSpread. Called
// with h.mu held.
func (h *Hub) reserve(n int) window {
	now := time.Now()
	w := window{start: now}
	if h.nextFree.After(now) {
		w.start = h.nextFree
	}
	d := min(time.Duration(n)*time.Second/time.Duration(h.o.PerSecond), h.o.MaxSpread)
	w.end = w.start.Add(d)
	if last := now.Add(h.o.MaxSpread); w.end.After(last) {
		w = window{last.Add(-d), last}
	}
	h.nextFree = w.end
	return w
}

func (h *Hub) flush(ctx context.Context) {
	h.mu.Lock()
	byEnv := map[uuid.UUID][]uuid.UUID{}
	soon := map[subKey]bool{}
	n := 0
	for u, s := range h.dirty {
		byEnv[u.key.env] = append(byEnv[u.key.env], u.id)
		if s && len(soon) < maxSoon {
			soon[subKey{u.key.env, u.id}] = true
			continue
		}
		for _, s := range u.streams {
			if !s.isPending() { // a pending event only gets a newer count
				n++
			}
		}
	}
	clear(h.dirty)
	var w window
	if n > 0 {
		w = h.reserve(n)
	}
	h.mu.Unlock()
	g := new(errgroup.Group)
	g.SetLimit(countParallel)
	for env, all := range byEnv {
		for ids := range slices.Chunk(all, countChunk) {
			g.Go(func() error {
				cctx, cancel := context.WithTimeout(ctx, countTimeout)
				defer cancel()
				counts, err := h.o.Count(cctx, env, ids)
				if err != nil {
					if ctx.Err() == nil {
						if h.logged.ok() {
							h.o.Log.Error("realtime: unread counts failed; trying again", "err", err)
						}
						h.Changed(env, ids)
					}
					return nil
				}
				h.deliver(env, ids, counts, soon, w)
				return nil
			})
		}
	}
	_ = g.Wait()
}

func (h *Hub) deliver(env uuid.UUID, ids []uuid.UUID, counts map[uuid.UUID]int32, soon map[subKey]bool, w window) {
	now := time.Now()
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, id := range ids {
		u := h.byID[subKey{env, id}]
		if u == nil {
			continue
		}
		for _, s := range u.streams {
			due := now
			if !soon[subKey{env, id}] {
				due = w.pick()
			}
			s.offer(counts[id], due, h.o.Interval)
		}
	}
}

// sleep waits for d and reports false if ctx ended first.
func sleep(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
