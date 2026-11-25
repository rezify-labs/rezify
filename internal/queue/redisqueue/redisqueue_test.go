package redisqueue_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"flag"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	tcredis "github.com/testcontainers/testcontainers-go/modules/redis"

	"github.com/rezify-labs/rezify/internal/queue"
	"github.com/rezify-labs/rezify/internal/queue/queuetest"
	"github.com/rezify-labs/rezify/internal/queue/redisqueue"
)

// redisImage is pinned by digest; 7.4 is the oldest Redis line the driver is tested on.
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

func prefix(t *testing.T) string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return "t" + hex.EncodeToString(b)
}

func newDriver(t *testing.T, o redisqueue.Options) *redisqueue.Driver {
	t.Helper()
	if testing.Short() {
		t.Skip("needs Docker")
	}
	if o.Prefix == "" {
		o.Prefix = prefix(t)
	}
	d := redisqueue.New(client, o)
	t.Cleanup(func() { _ = d.Close() })
	return d
}

func TestContract(t *testing.T) {
	queuetest.Run(t, func(t *testing.T) queue.Driver { return newDriver(t, redisqueue.Options{}) })
}

func qmsg(q, payload string) queue.Message {
	return queue.Message{Queue: q, Lane: queue.LaneBulk, Kind: "k", Payload: []byte(payload)}
}

func run(t *testing.T, d queue.Driver, o queue.ConsumeOptions, h queue.Handler) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = d.Consume(ctx, o, h) }()
	t.Cleanup(func() { cancel(); <-done })
}

func waitFor(t *testing.T, timeout time.Duration, cond func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for: %s", what)
}

// A worker with a short visibility timeout must not steal a job another worker is
// still running within its own, longer deadline.
func TestShortTimeoutWorkerCannotStealRunningJob(t *testing.T) {
	d := newDriver(t, redisqueue.Options{})
	ctx := context.Background()
	if _, err := d.Enqueue(ctx, qmsg("q", "long")); err != nil {
		t.Fatal(err)
	}
	var aCalls, bCalls atomic.Int32
	run(t, d, queue.ConsumeOptions{Queue: "q", VisibilityTimeout: 5 * time.Second}, func(context.Context, queue.Job) error {
		aCalls.Add(1)
		time.Sleep(800 * time.Millisecond)
		return nil
	})
	waitFor(t, 2*time.Second, func() bool { return aCalls.Load() == 1 }, "A started the job")
	run(t, d, queue.ConsumeOptions{Queue: "q", VisibilityTimeout: 100 * time.Millisecond}, func(context.Context, queue.Job) error {
		bCalls.Add(1)
		return nil
	})
	time.Sleep(1200 * time.Millisecond)
	if bCalls.Load() != 0 || aCalls.Load() != 1 {
		t.Fatalf("A ran %d times, B ran %d times; B stole a job still inside A's deadline", aCalls.Load(), bCalls.Load())
	}
}

func TestJobsSurviveDriverRestart(t *testing.T) {
	p := prefix(t)
	d1 := newDriver(t, redisqueue.Options{Prefix: p})
	if _, err := d1.Enqueue(context.Background(), qmsg("q", "persisted")); err != nil {
		t.Fatal(err)
	}
	_ = d1.Close()
	d2 := newDriver(t, redisqueue.Options{Prefix: p})
	var got atomic.Value
	run(t, d2, queue.ConsumeOptions{Queue: "q"}, func(_ context.Context, j queue.Job) error {
		got.Store(string(j.Payload))
		return nil
	})
	waitFor(t, 3*time.Second, func() bool { return got.Load() == "persisted" }, "job delivered by a new driver")
}

func TestDeadListKeepsNewest(t *testing.T) {
	d := newDriver(t, redisqueue.Options{MaxDead: 2})
	ctx := context.Background()
	for _, p := range []string{"0", "1", "2"} {
		if _, err := d.Enqueue(ctx, qmsg("q", p)); err != nil {
			t.Fatal(err)
		}
	}
	var calls atomic.Int32
	run(t, d, queue.ConsumeOptions{Queue: "q"}, func(context.Context, queue.Job) error {
		calls.Add(1)
		return queue.Permanent(errors.New("no"))
	})
	waitFor(t, 3*time.Second, func() bool { return calls.Load() == 3 }, "3 failures")
	waitFor(t, 3*time.Second, func() bool {
		dead, _ := d.DeadLetters(ctx, "q", 10)
		return len(dead) == 2 && string(dead[0].Payload) == "1" && string(dead[1].Payload) == "2"
	}, "dead list capped at the 2 newest")
}

// Releasing a unique key must not delete it when another job holds it by then.
func TestUniqueReleaseKeepsNewerHolder(t *testing.T) {
	p := prefix(t)
	d := newDriver(t, redisqueue.Options{Prefix: p})
	ctx := context.Background()
	m := qmsg("q", "x")
	m.UniqueKey = "otp-42"
	if _, err := d.Enqueue(ctx, m); err != nil {
		t.Fatal(err)
	}
	key := p + ":{q}:u:otp-42"
	if err := client.Set(ctx, key, "some-newer-job", 0).Err(); err != nil {
		t.Fatal(err)
	}
	var done atomic.Bool
	run(t, d, queue.ConsumeOptions{Queue: "q"}, func(context.Context, queue.Job) error { done.Store(true); return nil })
	waitFor(t, 3*time.Second, done.Load, "job processed")
	time.Sleep(200 * time.Millisecond)
	if v, _ := client.Get(ctx, key).Result(); v != "some-newer-job" {
		t.Fatalf("unique key = %q, the newer holder's key was released", v)
	}
}

func TestRejectsHashTagInQueueName(t *testing.T) {
	d := newDriver(t, redisqueue.Options{})
	if _, err := d.Enqueue(context.Background(), qmsg("a{b}", "x")); err == nil {
		t.Fatal("queue name with braces accepted; it would break the Redis Cluster hash tag")
	}
}
