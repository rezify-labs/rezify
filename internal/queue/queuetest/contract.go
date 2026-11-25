// Package queuetest holds the contract suite every queue.Driver must pass.
package queuetest

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rezify-labs/rezify/internal/queue"
)

// Run checks a driver against the queue contract. newDriver must return a fresh,
// empty driver; queue names are unique per subtest, so drivers may share a backend.
func Run(t *testing.T, newDriver func(t *testing.T) queue.Driver) {
	t.Run("delivers once and acks", func(t *testing.T) { testAck(t, newDriver(t)) })
	t.Run("retries after a handler error", func(t *testing.T) { testRetry(t, newDriver(t)) })
	t.Run("dead-letters after max attempts", func(t *testing.T) { testDeadLetter(t, newDriver(t)) })
	t.Run("dead-letters permanent errors at once", func(t *testing.T) { testPermanent(t, newDriver(t)) })
	t.Run("honours RetryAfter", func(t *testing.T) { testRetryAfter(t, newDriver(t)) })
	t.Run("depth counts unfinished jobs", func(t *testing.T) { testDepth(t, newDriver(t)) })
	t.Run("honours enqueue delay", func(t *testing.T) { testDelay(t, newDriver(t)) })
	t.Run("serves transactional before bulk", func(t *testing.T) { testLanePriority(t, newDriver(t)) })
	t.Run("rejects duplicate unique keys while pending", func(t *testing.T) { testUnique(t, newDriver(t)) })
	t.Run("redelivers a job held past visibility timeout", func(t *testing.T) { testCrashRedelivery(t, newDriver(t)) })
	t.Run("never double-delivers across consumers", func(t *testing.T) { testNoDoubleDelivery(t, newDriver(t)) })
	t.Run("rejects invalid messages", func(t *testing.T) { testValidation(t, newDriver(t)) })
	t.Run("dead-letters a job that keeps timing out", func(t *testing.T) { testTimeoutDeadLetters(t, newDriver(t)) })
	t.Run("a hung job cannot starve the queue", func(t *testing.T) { testHungJobDoesNotStarve(t, newDriver(t)) })
	t.Run("ignores a stale ack from an expired delivery", func(t *testing.T) { testStaleAckIgnored(t, newDriver(t)) })
	t.Run("ignores a stale failure from an expired delivery", func(t *testing.T) { testStaleFailureIgnored(t, newDriver(t)) })
	t.Run("frees the unique key after dead-lettering", func(t *testing.T) { testUniqueFreedAfterDeadLetter(t, newDriver(t)) })
	t.Run("scopes unique keys per queue", func(t *testing.T) { testUniquePerQueue(t, newDriver(t)) })
	t.Run("respects the dead-letter limit", func(t *testing.T) { testDeadLetterLimit(t, newDriver(t)) })
	t.Run("recovers from a panicking handler", func(t *testing.T) { testPanicRecovered(t, newDriver(t)) })
	t.Run("isolates payloads between deliveries", func(t *testing.T) { testPayloadIsolation(t, newDriver(t)) })
	t.Run("starts no job after cancellation", func(t *testing.T) { testNoStartAfterCancel(t, newDriver(t)) })
}

// gate blocks handlers until opened; opening twice is safe.
type gate struct {
	ch   chan struct{}
	once sync.Once
}

func newGate() *gate  { return &gate{ch: make(chan struct{})} }
func (g *gate) open() { g.once.Do(func() { close(g.ch) }) }
func (g *gate) wait() { <-g.ch }

type attemptLog struct {
	mu sync.Mutex
	a  []int
}

func (l *attemptLog) add(n int) { l.mu.Lock(); l.a = append(l.a, n); l.mu.Unlock() }
func (l *attemptLog) get() []int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]int(nil), l.a...)
}
func (l *attemptLog) has(n int) bool {
	for _, x := range l.get() {
		if x == n {
			return true
		}
	}
	return false
}

func qname(t *testing.T) string {
	return "ct-" + strings.NewReplacer("/", "-", " ", "_").Replace(t.Name()) + "-" + fmt.Sprint(time.Now().UnixNano())
}

func msg(q string, lane queue.Lane, payload string) queue.Message {
	return queue.Message{Queue: q, Lane: lane, Kind: "test", Payload: []byte(payload)}
}

func fastOpts(q string) queue.ConsumeOptions {
	return queue.ConsumeOptions{
		Queue:             q,
		Concurrency:       1,
		MaxAttempts:       3,
		VisibilityTimeout: 2 * time.Second,
		Backoff:           func(int) time.Duration { return 20 * time.Millisecond },
	}
}

type consumer struct {
	cancel context.CancelFunc
	done   chan struct{}
}

func (c consumer) stop() { c.cancel(); <-c.done }

// consume runs Consume in the background; the test's cleanup stops it.
func consume(t *testing.T, d queue.Driver, o queue.ConsumeOptions, h queue.Handler) consumer {
	ctx, cancel := context.WithCancel(context.Background())
	c := consumer{cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(c.done)
		if err := d.Consume(ctx, o, h); err != nil {
			t.Errorf("Consume: %v", err)
		}
	}()
	t.Cleanup(c.stop)
	return c
}

func eventually(t *testing.T, timeout time.Duration, cond func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out after %s waiting for: %s", timeout, what)
}

func enqueue(t *testing.T, d queue.Driver, m queue.Message) {
	t.Helper()
	if _, err := d.Enqueue(context.Background(), m); err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
}

func testAck(t *testing.T, d queue.Driver) {
	q := qname(t)
	enqueue(t, d, msg(q, queue.LaneBulk, "hello"))
	var calls atomic.Int32
	var got atomic.Value
	consume(t, d, fastOpts(q), func(_ context.Context, j queue.Job) error {
		calls.Add(1)
		got.Store(j)
		return nil
	})
	eventually(t, 2*time.Second, func() bool { return calls.Load() == 1 }, "first delivery")
	time.Sleep(300 * time.Millisecond)
	if n := calls.Load(); n != 1 {
		t.Fatalf("acked job delivered %d times", n)
	}
	j := got.Load().(queue.Job)
	if j.Attempt != 1 || string(j.Payload) != "hello" || j.Kind != "test" || j.Lane != queue.LaneBulk || j.ID == "" {
		t.Fatalf("unexpected job: %+v", j)
	}
}

func testRetry(t *testing.T, d queue.Driver) {
	q := qname(t)
	enqueue(t, d, msg(q, queue.LaneBulk, "x"))
	var attempts []int
	var mu sync.Mutex
	consume(t, d, fastOpts(q), func(_ context.Context, j queue.Job) error {
		mu.Lock()
		attempts = append(attempts, j.Attempt)
		mu.Unlock()
		if j.Attempt == 1 {
			return errors.New("temporary")
		}
		return nil
	})
	eventually(t, 2*time.Second, func() bool { mu.Lock(); defer mu.Unlock(); return len(attempts) == 2 }, "retry")
	time.Sleep(200 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	if len(attempts) != 2 || attempts[0] != 1 || attempts[1] != 2 {
		t.Fatalf("attempts = %v, want [1 2]", attempts)
	}
	dead, err := d.DeadLetters(context.Background(), q, 10)
	if err != nil || len(dead) != 0 {
		t.Fatalf("dead letters = %v, %v", dead, err)
	}
}

func testDeadLetter(t *testing.T, d queue.Driver) {
	q := qname(t)
	enqueue(t, d, msg(q, queue.LaneBulk, "doomed"))
	var calls atomic.Int32
	consume(t, d, fastOpts(q), func(context.Context, queue.Job) error {
		calls.Add(1)
		return errors.New("always fails")
	})
	var dead []queue.Job
	eventually(t, 3*time.Second, func() bool {
		dead, _ = d.DeadLetters(context.Background(), q, 10)
		return len(dead) == 1
	}, "job in dead-letter queue")
	time.Sleep(200 * time.Millisecond)
	if calls.Load() != 3 || dead[0].Attempt != 3 || string(dead[0].Payload) != "doomed" {
		t.Fatalf("calls = %d, dead = %+v", calls.Load(), dead[0])
	}
}

func testPermanent(t *testing.T, d queue.Driver) {
	q := qname(t)
	enqueue(t, d, msg(q, queue.LaneBulk, "bad"))
	var calls atomic.Int32
	consume(t, d, fastOpts(q), func(context.Context, queue.Job) error {
		calls.Add(1)
		return queue.Permanent(errors.New("invalid token"))
	})
	eventually(t, 2*time.Second, func() bool {
		dead, _ := d.DeadLetters(context.Background(), q, 10)
		return len(dead) == 1
	}, "permanent failure dead-lettered")
	time.Sleep(200 * time.Millisecond)
	if calls.Load() != 1 {
		t.Fatalf("permanent failure retried: %d calls", calls.Load())
	}
}

func testRetryAfter(t *testing.T, d queue.Driver) {
	q := qname(t)
	enqueue(t, d, msg(q, queue.LaneBulk, "x"))
	var mu sync.Mutex
	var seen []time.Time
	consume(t, d, fastOpts(q), func(_ context.Context, j queue.Job) error {
		mu.Lock()
		seen = append(seen, time.Now())
		mu.Unlock()
		if j.Attempt == 1 {
			return queue.RetryAfter(400 * time.Millisecond)
		}
		return nil
	})
	eventually(t, 3*time.Second, func() bool { mu.Lock(); defer mu.Unlock(); return len(seen) == 2 }, "second delivery")
	mu.Lock()
	defer mu.Unlock()
	if gap := seen[1].Sub(seen[0]); gap < 380*time.Millisecond {
		t.Fatalf("redelivered after %v, want >= 400ms", gap)
	}
}

func testDelay(t *testing.T, d queue.Driver) {
	q := qname(t)
	start := time.Now()
	m := msg(q, queue.LaneBulk, "later")
	m.Delay = 400 * time.Millisecond
	enqueue(t, d, m)
	var at atomic.Int64
	consume(t, d, fastOpts(q), func(context.Context, queue.Job) error {
		at.Store(time.Since(start).Milliseconds())
		return nil
	})
	eventually(t, 3*time.Second, func() bool { return at.Load() > 0 }, "delayed delivery")
	if at.Load() < 380 {
		t.Fatalf("delivered after %dms, want >= 400ms", at.Load())
	}
}

func testLanePriority(t *testing.T, d queue.Driver) {
	q := qname(t)
	for i := range 5 {
		enqueue(t, d, msg(q, queue.LaneBulk, fmt.Sprint("b", i)))
	}
	for i := range 5 {
		enqueue(t, d, msg(q, queue.LaneTransactional, fmt.Sprint("t", i)))
	}
	var mu sync.Mutex
	var order []queue.Lane
	consume(t, d, fastOpts(q), func(_ context.Context, j queue.Job) error {
		mu.Lock()
		order = append(order, j.Lane)
		mu.Unlock()
		return nil
	})
	eventually(t, 3*time.Second, func() bool { mu.Lock(); defer mu.Unlock(); return len(order) == 10 }, "all 10 jobs")
	mu.Lock()
	defer mu.Unlock()
	for i := range 5 {
		if order[i] != queue.LaneTransactional {
			t.Fatalf("delivery order %v: bulk served before all transactional jobs", order)
		}
	}
}

func testUnique(t *testing.T, d queue.Driver) {
	q := qname(t)
	m := msg(q, queue.LaneTransactional, "otp")
	m.UniqueKey = "user-42-otp"
	enqueue(t, d, m)
	if _, err := d.Enqueue(context.Background(), m); !errors.Is(err, queue.ErrDuplicate) {
		t.Fatalf("second enqueue err = %v, want ErrDuplicate", err)
	}
	var calls atomic.Int32
	consume(t, d, fastOpts(q), func(context.Context, queue.Job) error { calls.Add(1); return nil })
	eventually(t, 2*time.Second, func() bool { return calls.Load() == 1 }, "unique job processed")
	eventually(t, 2*time.Second, func() bool {
		_, err := d.Enqueue(context.Background(), m)
		return err == nil
	}, "unique key released after ack")
}

func testCrashRedelivery(t *testing.T, d queue.Driver) {
	q := qname(t)
	enqueue(t, d, msg(q, queue.LaneBulk, "stuck"))

	release := make(chan struct{})
	var seenByA atomic.Bool
	optsA := fastOpts(q)
	optsA.VisibilityTimeout = 300 * time.Millisecond
	a := consume(t, d, optsA, func(context.Context, queue.Job) error {
		seenByA.Store(true)
		<-release // simulates a hung or crashed worker: never reports a result in time
		return nil
	})
	t.Cleanup(func() { close(release) }) // runs before a.stop (cleanups are LIFO)
	eventually(t, 2*time.Second, seenByA.Load, "consumer A received the job")
	a.cancel()

	var gotB atomic.Value
	optsB := fastOpts(q)
	optsB.VisibilityTimeout = 300 * time.Millisecond
	consume(t, d, optsB, func(_ context.Context, j queue.Job) error { gotB.Store(j); return nil })
	eventually(t, 3*time.Second, func() bool { return gotB.Load() != nil }, "redelivery to consumer B")
	if j := gotB.Load().(queue.Job); j.Attempt != 2 {
		t.Fatalf("redelivered attempt = %d, want 2", j.Attempt)
	}
}

func testNoDoubleDelivery(t *testing.T, d queue.Driver) {
	q := qname(t)
	const n = 200
	for i := range n {
		enqueue(t, d, msg(q, queue.LaneBulk, fmt.Sprint(i)))
	}
	var mu sync.Mutex
	counts := map[string]int{}
	h := func(_ context.Context, j queue.Job) error {
		mu.Lock()
		counts[string(j.Payload)]++
		mu.Unlock()
		return nil
	}
	o := fastOpts(q)
	o.Concurrency = 8
	consume(t, d, o, h)
	consume(t, d, o, h)
	eventually(t, 5*time.Second, func() bool { mu.Lock(); defer mu.Unlock(); return len(counts) == n }, "all jobs delivered")
	time.Sleep(300 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	for p, c := range counts {
		if c != 1 {
			t.Fatalf("job %s delivered %d times", p, c)
		}
	}
}

func testValidation(t *testing.T, d queue.Driver) {
	for _, m := range []queue.Message{
		{Lane: queue.LaneBulk, Kind: "k"},
		{Queue: "q", Lane: "urgent", Kind: "k"},
	} {
		if _, err := d.Enqueue(context.Background(), m); err == nil {
			t.Errorf("invalid message accepted: %+v", m)
		}
	}
}

func testTimeoutDeadLetters(t *testing.T, d queue.Driver) {
	q := qname(t)
	enqueue(t, d, msg(q, queue.LaneBulk, "slow"))
	var calls atomic.Int32
	o := fastOpts(q)
	o.MaxAttempts = 2
	o.VisibilityTimeout = 150 * time.Millisecond
	consume(t, d, o, func(ctx context.Context, _ queue.Job) error {
		calls.Add(1)
		<-ctx.Done() // a well-behaved handler stops when its delivery deadline passes
		return ctx.Err()
	})
	eventually(t, 3*time.Second, func() bool {
		dead, _ := d.DeadLetters(context.Background(), q, 10)
		return len(dead) == 1 && dead[0].Attempt == 2
	}, "timed-out job dead-lettered after 2 attempts")
	time.Sleep(300 * time.Millisecond)
	if calls.Load() != 2 {
		t.Fatalf("handler called %d times, want 2", calls.Load())
	}
}

func testHungJobDoesNotStarve(t *testing.T, d queue.Driver) {
	q := qname(t)
	enqueue(t, d, msg(q, queue.LaneBulk, "poison"))
	stuck := newGate()
	var otp atomic.Int32
	var poisonSeen atomic.Bool
	o := fastOpts(q)
	o.Concurrency = 3
	o.MaxAttempts = 2
	o.VisibilityTimeout = 100 * time.Millisecond
	consume(t, d, o, func(_ context.Context, j queue.Job) error {
		if string(j.Payload) == "poison" {
			poisonSeen.Store(true)
			stuck.wait() // ignores its context entirely, like a provider call with no timeout
			return nil
		}
		otp.Add(1)
		return nil
	})
	t.Cleanup(stuck.open)
	eventually(t, 2*time.Second, poisonSeen.Load, "poison job started")
	enqueue(t, d, msg(q, queue.LaneTransactional, "otp"))
	eventually(t, 3*time.Second, func() bool { return otp.Load() == 1 }, "OTP processed while a poison job hangs")
	eventually(t, 3*time.Second, func() bool {
		dead, _ := d.DeadLetters(context.Background(), q, 10)
		return len(dead) == 1 && string(dead[0].Payload) == "poison"
	}, "hung job dead-lettered after max attempts")
}

func testStaleAckIgnored(t *testing.T, d queue.Driver) {
	q := qname(t)
	enqueue(t, d, msg(q, queue.LaneBulk, "x"))
	holdA := newGate()
	var aGot atomic.Bool
	oA := fastOpts(q)
	oA.MaxAttempts = 5
	oA.VisibilityTimeout = 200 * time.Millisecond
	a := consume(t, d, oA, func(context.Context, queue.Job) error {
		aGot.Store(true)
		holdA.wait()
		return nil // arrives after the job was handed to B: must be ignored
	})
	t.Cleanup(holdA.open)
	eventually(t, 2*time.Second, aGot.Load, "A received the job")
	a.cancel()

	holdB := newGate()
	var log attemptLog
	oB := fastOpts(q)
	oB.MaxAttempts = 5
	oB.VisibilityTimeout = 5 * time.Second
	consume(t, d, oB, func(_ context.Context, j queue.Job) error {
		log.add(j.Attempt)
		if j.Attempt == 2 {
			holdB.wait()
			return errors.New("consumer B failed")
		}
		return nil
	})
	t.Cleanup(holdB.open)
	eventually(t, 3*time.Second, func() bool { return log.has(2) }, "B received attempt 2")
	holdA.open()
	time.Sleep(200 * time.Millisecond)
	holdB.open()
	eventually(t, 3*time.Second, func() bool { return log.has(3) }, "B's failure retried despite A's stale ack")
}

func testStaleFailureIgnored(t *testing.T, d queue.Driver) {
	q := qname(t)
	enqueue(t, d, msg(q, queue.LaneBulk, "x"))
	holdA := newGate()
	var aGot atomic.Bool
	oA := fastOpts(q)
	oA.MaxAttempts = 5
	oA.VisibilityTimeout = 200 * time.Millisecond
	// A stays running (slow, not crashed), so its late failure really reaches the driver.
	consume(t, d, oA, func(context.Context, queue.Job) error {
		aGot.Store(true)
		holdA.wait()
		return errors.New("consumer A failed late") // must not requeue a job B is still running
	})
	t.Cleanup(holdA.open)
	eventually(t, 2*time.Second, aGot.Load, "A received the job")

	holdB := newGate()
	var log attemptLog
	oB := fastOpts(q)
	oB.MaxAttempts = 5
	oB.Concurrency = 2
	oB.VisibilityTimeout = 5 * time.Second
	consume(t, d, oB, func(_ context.Context, j queue.Job) error {
		log.add(j.Attempt)
		if j.Attempt == 2 {
			holdB.wait()
		}
		return nil
	})
	t.Cleanup(holdB.open)
	eventually(t, 3*time.Second, func() bool { return log.has(2) }, "B received attempt 2")
	holdA.open()
	time.Sleep(300 * time.Millisecond)
	if got := log.get(); len(got) != 1 {
		t.Fatalf("deliveries while B still held the job: %v, want [2]", got)
	}
	holdB.open()
	time.Sleep(200 * time.Millisecond)
	if got := log.get(); len(got) != 1 {
		t.Fatalf("deliveries after B acked: %v, want [2]", got)
	}
}

func testUniqueFreedAfterDeadLetter(t *testing.T, d queue.Driver) {
	q := qname(t)
	m := msg(q, queue.LaneBulk, "x")
	m.UniqueKey = "k"
	enqueue(t, d, m)
	consume(t, d, fastOpts(q), func(context.Context, queue.Job) error { return queue.Permanent(errors.New("no")) })
	eventually(t, 2*time.Second, func() bool {
		dead, _ := d.DeadLetters(context.Background(), q, 10)
		return len(dead) == 1
	}, "dead-lettered")
	eventually(t, 2*time.Second, func() bool {
		_, err := d.Enqueue(context.Background(), m)
		return err == nil
	}, "unique key released after dead-letter")
}

func testUniquePerQueue(t *testing.T, d queue.Driver) {
	q1, q2 := qname(t)+"-a", qname(t)+"-b"
	m1, m2 := msg(q1, queue.LaneBulk, "x"), msg(q2, queue.LaneBulk, "x")
	m1.UniqueKey, m2.UniqueKey = "same", "same"
	enqueue(t, d, m1)
	if _, err := d.Enqueue(context.Background(), m2); err != nil {
		t.Fatalf("same unique key in another queue rejected: %v", err)
	}
}

func testDeadLetterLimit(t *testing.T, d queue.Driver) {
	q := qname(t)
	for i := range 3 {
		enqueue(t, d, msg(q, queue.LaneBulk, fmt.Sprint(i)))
	}
	consume(t, d, fastOpts(q), func(context.Context, queue.Job) error { return queue.Permanent(errors.New("no")) })
	eventually(t, 2*time.Second, func() bool {
		dead, _ := d.DeadLetters(context.Background(), q, 10)
		return len(dead) == 3
	}, "3 dead letters")
	dead, err := d.DeadLetters(context.Background(), q, 2)
	if err != nil || len(dead) != 2 {
		t.Fatalf("DeadLetters(limit 2) = %d jobs, %v", len(dead), err)
	}
}

func testPanicRecovered(t *testing.T, d queue.Driver) {
	q := qname(t)
	enqueue(t, d, msg(q, queue.LaneBulk, "x"))
	var log attemptLog
	consume(t, d, fastOpts(q), func(_ context.Context, j queue.Job) error {
		log.add(j.Attempt)
		if j.Attempt == 1 {
			panic("malformed payload")
		}
		return nil
	})
	eventually(t, 2*time.Second, func() bool { return log.has(2) }, "retry after a panic")
}

func testPayloadIsolation(t *testing.T, d queue.Driver) {
	q := qname(t)
	enqueue(t, d, msg(q, queue.LaneBulk, "original"))
	var second atomic.Value
	consume(t, d, fastOpts(q), func(_ context.Context, j queue.Job) error {
		if j.Attempt == 1 {
			copy(j.Payload, "XXXXXXXX") // a handler that decrypts in place
			return errors.New("retry")
		}
		second.Store(string(j.Payload))
		return nil
	})
	eventually(t, 2*time.Second, func() bool { return second.Load() != nil }, "second delivery")
	if got := second.Load().(string); got != "original" {
		t.Fatalf("redelivered payload = %q, want %q", got, "original")
	}
}

func testNoStartAfterCancel(t *testing.T, d queue.Driver) {
	q := qname(t)
	enqueue(t, d, msg(q, queue.LaneBulk, "x"))
	var calls atomic.Int32
	h := func(context.Context, queue.Job) error { calls.Add(1); return nil }
	for range 50 {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if err := d.Consume(ctx, fastOpts(q), h); err != nil {
			t.Fatal(err)
		}
	}
	if calls.Load() != 0 {
		t.Fatalf("a cancelled consumer started %d jobs", calls.Load())
	}
	var attempt atomic.Int32
	consume(t, d, fastOpts(q), func(_ context.Context, j queue.Job) error { attempt.Store(int32(j.Attempt)); return nil })
	eventually(t, 2*time.Second, func() bool { return attempt.Load() != 0 }, "delivery to a live consumer")
	if attempt.Load() != 1 {
		t.Fatalf("first live delivery is attempt %d, want 1 (no attempt burned)", attempt.Load())
	}
}

func testDepth(t *testing.T, d queue.Driver) {
	ctx := context.Background()
	q := qname(t)
	depth := func() int64 {
		t.Helper()
		n, err := d.Depth(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := depth(); n != 0 {
		t.Fatalf("empty queue depth = %d", n)
	}
	for _, m := range []queue.Message{
		{Queue: q, Lane: queue.LaneTransactional, Kind: "k"},
		{Queue: q, Lane: queue.LaneBulk, Kind: "k"},
		{Queue: q, Lane: queue.LaneBulk, Kind: "k", Delay: time.Hour},
	} {
		if _, err := d.Enqueue(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	if n := depth(); n != 3 {
		t.Fatalf("depth = %d, want 3 (two ready, one delayed)", n)
	}
	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	release := make(chan struct{})
	started := make(chan struct{}, 2)
	done := make(chan error, 1)
	go func() {
		done <- d.Consume(cctx, queue.ConsumeOptions{Queue: q, Concurrency: 2}, func(context.Context, queue.Job) error {
			started <- struct{}{}
			<-release
			return nil
		})
	}()
	<-started
	<-started
	if n := depth(); n != 3 {
		t.Fatalf("depth with two jobs in flight = %d, want 3", n)
	}
	close(release)
	eventually(t, 2*time.Second, func() bool { return depth() == 1 }, "settled jobs leave the depth")
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
