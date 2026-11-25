package memqueue_test

import (
	"context"
	"errors"
	"testing"

	"github.com/rezify-labs/rezify/internal/queue"
	"github.com/rezify-labs/rezify/internal/queue/memqueue"
	"github.com/rezify-labs/rezify/internal/queue/queuetest"
)

func TestContract(t *testing.T) {
	queuetest.Run(t, func(t *testing.T) queue.Driver {
		d := memqueue.New()
		t.Cleanup(func() { _ = d.Close() })
		return d
	})
}

func TestLimits(t *testing.T) {
	ctx := context.Background()
	d := memqueue.NewWithLimits(2, 1)
	m := queue.Message{Queue: "q", Lane: queue.LaneBulk, Kind: "k"}
	for range 2 {
		if _, err := d.Enqueue(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.Enqueue(ctx, m); !errors.Is(err, memqueue.ErrFull) {
		t.Fatalf("third enqueue err = %v, want ErrFull", err)
	}
	if dead, _ := d.DeadLetters(ctx, "never-used", 10); dead != nil {
		t.Fatalf("unknown queue returned %v", dead)
	}
}
