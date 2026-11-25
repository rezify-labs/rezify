// Package redisqueue is the production queue.Driver, built on Redis Streams (Redis 6.2+).
//
// Layout for queue q (all keys share the hash tag {q}, so Redis Cluster keeps a queue
// on one slot): a hash per job, one stream per lane read through the consumer group
// "rezify", a sorted set of delayed jobs, a capped list of dead jobs and one key per
// held unique key. See docs/plans/2026-11-25-phase-1.2-redis-queue.md.
package redisqueue

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/rezify-labs/rezify/internal/queue"
)

const group = "rezify"

// settleTimeout bounds the Redis calls that record a result. They run detached from the
// consumer's context so a shutdown never drops an ack that the handler already earned.
const settleTimeout = 10 * time.Second

var errClosed = errors.New("redisqueue: driver is closed")

// Options configures a Driver. Zero values pick the defaults.
type Options struct {
	Prefix    string        // key prefix, default "rzq"
	MaxDead   int           // dead letters kept per queue, default 10_000 (oldest dropped)
	UniqueTTL time.Duration // safety expiry for unique keys, default 7 days
	Block     time.Duration // how long an idle consumer waits for transactional work, default 100ms
}

// Driver implements queue.Driver on Redis. The caller owns the client.
type Driver struct {
	rdb    redis.UniversalClient
	o      Options
	closed atomic.Bool
}

// New returns a driver that uses rdb.
func New(rdb redis.UniversalClient, o Options) *Driver {
	if o.Prefix == "" {
		o.Prefix = "rzq"
	}
	if o.MaxDead < 1 {
		o.MaxDead = 10_000
	}
	if o.UniqueTTL <= 0 {
		o.UniqueTTL = 7 * 24 * time.Hour
	}
	if o.Block <= 0 {
		o.Block = 100 * time.Millisecond
	}
	return &Driver{rdb: rdb, o: o}
}

type keys struct{ base string }

func (d *Driver) keys(q string) keys      { return keys{base: d.o.Prefix + ":{" + q + "}:"} }
func (k keys) job(id string) string       { return k.base + "job:" + id }
func (k keys) stream(l queue.Lane) string { return k.base + "s:" + string(l) }
func (k keys) delayed() string            { return k.base + "delayed" }
func (k keys) dead() string               { return k.base + "dead" }
func (k keys) inflight() string           { return k.base + "inflight" }
func (k keys) unique(key string) string   { return k.base + "u:" + key }
func (k keys) uniqueOr(id, key string) (string, string) {
	if key == "" {
		return k.job(id), "0" // placeholder in the same slot; the script ignores it
	}
	return k.unique(key), "1"
}

func newID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// Enqueue implements queue.Driver.
func (d *Driver) Enqueue(ctx context.Context, m queue.Message) (string, error) {
	if err := m.Validate(); err != nil {
		return "", err
	}
	if d.closed.Load() {
		return "", errClosed
	}
	if strings.ContainsAny(m.Queue, "{}") {
		return "", errors.New("redisqueue: queue names cannot contain { or }")
	}
	id := newID()
	k := d.keys(m.Queue)
	uniq, has := k.uniqueOr(id, m.UniqueKey)
	ok, err := enqueueScript.Run(ctx, d.rdb,
		[]string{k.job(id), uniq, k.delayed(), k.stream(m.Lane)},
		has, id, m.Kind, string(m.Lane), m.Payload, m.Delay.Milliseconds(), d.o.UniqueTTL.Milliseconds(), m.UniqueKey,
	).Int()
	if err != nil {
		return "", fmt.Errorf("redisqueue: enqueue: %w", err)
	}
	if ok == 0 {
		return "", queue.ErrDuplicate
	}
	return id, nil
}

// delivery is one job started by fetchScript.
type delivery struct {
	verdict string // "run", or "bury" for a reclaimed job out of attempts
	stream  string
	entryID string
	unique  string
	job     queue.Job
}

func (dl delivery) member() string { return string(dl.job.Lane) + "|" + dl.entryID + "|" + dl.job.ID }

// Consume implements queue.Driver.
func (d *Driver) Consume(ctx context.Context, o queue.ConsumeOptions, h queue.Handler) error {
	o = o.Normalize()
	if o.Queue == "" {
		return errors.New("redisqueue: ConsumeOptions.Queue is required")
	}
	if ctx.Err() != nil {
		return nil
	}
	k := d.keys(o.Queue)
	for _, l := range []queue.Lane{queue.LaneTransactional, queue.LaneBulk} {
		err := d.rdb.XGroupCreateMkStream(ctx, k.stream(l), group, "0").Err()
		if err != nil && !strings.Contains(err.Error(), "BUSYGROUP") {
			if ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("redisqueue: create consumer group: %w", err)
		}
	}
	consumer := "c-" + newID()
	slots := make(chan struct{}, o.Concurrency)
	var wg sync.WaitGroup
	defer wg.Wait()
	for {
		select {
		case <-ctx.Done():
			return nil
		case slots <- struct{}{}:
		}
		// select picks at random when both cases are ready; never start a job once cancelled.
		if ctx.Err() != nil {
			<-slots
			return nil
		}
		// Running handlers only ever free slots, so this many can be filled without blocking.
		free := cap(slots) - len(slots) + 1
		batch, err := d.fetch(ctx, k, consumer, o, free)
		if err != nil {
			<-slots
			if ctx.Err() != nil {
				return nil
			}
			time.Sleep(100 * time.Millisecond) // Redis is unreachable: back off instead of spinning
			continue
		}
		if len(batch) == 0 {
			<-slots
			d.waitForWork(ctx, k)
			continue
		}
		for i, dl := range batch {
			if i > 0 {
				slots <- struct{}{}
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer func() { <-slots }()
				d.process(ctx, k, o, h, dl)
			}()
		}
	}
}

// waitForWork blocks until a transactional job arrives or Block passes. It only wakes
// the loop; fetchScript does the real, atomic read. Bulk and delayed work is picked up
// on the next poll, at most one Block interval later.
func (d *Driver) waitForWork(ctx context.Context, k keys) {
	_ = d.rdb.XRead(ctx, &redis.XReadArgs{
		Streams: []string{k.stream(queue.LaneTransactional), "$"},
		Count:   1,
		Block:   d.o.Block,
	}).Err()
}

func (d *Driver) fetch(ctx context.Context, k keys, consumer string, o queue.ConsumeOptions, n int) ([]delivery, error) {
	res, err := fetchScript.Run(ctx, d.rdb,
		[]string{k.delayed(), k.stream(queue.LaneTransactional), k.stream(queue.LaneBulk), k.inflight()},
		group, consumer, n, o.VisibilityTimeout.Milliseconds(), o.MaxAttempts, k.base+"job:",
	).Slice()
	if errors.Is(err, redis.Nil) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	str := func(v any) string { s, _ := v.(string); return s }
	out := make([]delivery, 0, len(res)/8)
	for i := 0; i+7 < len(res); i += 8 {
		lane := queue.Lane(str(res[i+1]))
		attempt, _ := res[i+4].(int64)
		out = append(out, delivery{
			verdict: str(res[i]),
			stream:  k.stream(lane),
			entryID: str(res[i+2]),
			unique:  str(res[i+7]),
			job: queue.Job{
				ID: str(res[i+3]), Queue: o.Queue, Lane: lane, Kind: str(res[i+5]),
				Payload: []byte(str(res[i+6])), Attempt: int(attempt),
			},
		})
	}
	return out, nil
}

// process runs one delivery and records its result.
func (d *Driver) process(ctx context.Context, k keys, o queue.ConsumeOptions, h queue.Handler, dl delivery) {
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), settleTimeout)
	defer cancel()
	if dl.verdict == "bury" {
		d.bury(sctx, k, dl)
		return
	}
	herr := queue.RunHandler(ctx, o, h, dl.job)
	if herr != nil && ctx.Err() != nil {
		return // shutting down: the job is redelivered after its deadline
	}
	switch {
	case herr == nil:
		uniq, has := k.uniqueOr(dl.job.ID, dl.unique)
		_ = ackScript.Run(sctx, d.rdb, []string{k.job(dl.job.ID), dl.stream, uniq, k.inflight()},
			dl.job.Attempt, dl.entryID, group, dl.job.ID, has, dl.member()).Err()
	case queue.IsPermanent(herr) || dl.job.Attempt >= o.MaxAttempts:
		d.bury(sctx, k, dl)
	default:
		delay, ok := queue.RetryDelay(herr)
		if !ok {
			delay = o.Backoff(dl.job.Attempt)
		}
		_ = retryScript.Run(sctx, d.rdb, []string{k.job(dl.job.ID), dl.stream, k.delayed(), k.inflight()},
			dl.job.Attempt, dl.entryID, group, dl.job.ID, delay.Milliseconds(), string(dl.job.Lane), dl.member()).Err()
	}
}

type deadJob struct {
	ID      string     `json:"id"`
	Lane    queue.Lane `json:"lane"`
	Kind    string     `json:"kind"`
	Payload []byte     `json:"payload"`
	Attempt int        `json:"attempt"`
}

func (d *Driver) bury(ctx context.Context, k keys, dl delivery) {
	j := dl.job
	body, err := json.Marshal(deadJob{ID: j.ID, Lane: j.Lane, Kind: j.Kind, Payload: j.Payload, Attempt: j.Attempt})
	if err != nil {
		return
	}
	uniq, has := k.uniqueOr(j.ID, dl.unique)
	_ = buryScript.Run(ctx, d.rdb, []string{k.job(j.ID), dl.stream, k.dead(), uniq, k.inflight()},
		j.Attempt, dl.entryID, group, j.ID, has, d.o.MaxDead, body, dl.member()).Err()
}

// DeadLetters implements queue.Driver: up to limit dead jobs, oldest first.
func (d *Driver) DeadLetters(ctx context.Context, q string, limit int) ([]queue.Job, error) {
	end := int64(-1)
	if limit > 0 {
		end = int64(limit - 1)
	}
	raw, err := d.rdb.LRange(ctx, d.keys(q).dead(), 0, end).Result()
	if err != nil {
		return nil, fmt.Errorf("redisqueue: dead letters: %w", err)
	}
	out := make([]queue.Job, 0, len(raw))
	for _, r := range raw {
		var dj deadJob
		if err := json.Unmarshal([]byte(r), &dj); err != nil {
			return nil, fmt.Errorf("redisqueue: decode dead letter: %w", err)
		}
		out = append(out, queue.Job{ID: dj.ID, Queue: q, Lane: dj.Lane, Kind: dj.Kind, Payload: dj.Payload, Attempt: dj.Attempt})
	}
	return out, nil
}

// Depth implements queue.Driver. Stream entries are deleted when a job settles, so the
// streams hold ready and in-flight jobs; the delayed set holds the rest.
func (d *Driver) Depth(ctx context.Context, q string) (int64, error) {
	k := d.keys(q)
	p := d.rdb.Pipeline()
	tx := p.XLen(ctx, k.stream(queue.LaneTransactional))
	bulk := p.XLen(ctx, k.stream(queue.LaneBulk))
	delayed := p.ZCard(ctx, k.delayed())
	if _, err := p.Exec(ctx); err != nil && !errors.Is(err, redis.Nil) {
		return 0, fmt.Errorf("redisqueue: depth: %w", err)
	}
	return tx.Val() + bulk.Val() + delayed.Val(), nil
}

// Close implements queue.Driver. Later Enqueue calls fail; the caller closes the client.
func (d *Driver) Close() error {
	d.closed.Store(true)
	return nil
}
