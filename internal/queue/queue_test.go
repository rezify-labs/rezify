package queue

import (
	"errors"
	"testing"
	"time"
)

func TestMessageValidate(t *testing.T) {
	ok := Message{Queue: "plan", Lane: LaneBulk, Kind: "plan"}
	if err := ok.Validate(); err != nil {
		t.Fatalf("valid message rejected: %v", err)
	}
	bad := []Message{
		{Lane: LaneBulk, Kind: "k"},
		{Queue: "q", Lane: "urgent", Kind: "k"},
		{Queue: "q", Lane: LaneBulk},
		{Queue: "q", Lane: LaneBulk, Kind: "k", Delay: -time.Second},
	}
	for _, m := range bad {
		if m.Validate() == nil {
			t.Errorf("invalid message accepted: %+v", m)
		}
	}
}

func TestErrorHelpers(t *testing.T) {
	d, ok := RetryDelay(RetryAfter(3 * time.Second))
	if !ok || d != 3*time.Second {
		t.Fatalf("RetryDelay = %v %v", d, ok)
	}
	if _, ok := RetryDelay(errors.New("x")); ok {
		t.Fatal("plain error reported a retry delay")
	}
	base := errors.New("bad token")
	p := Permanent(base)
	if !IsPermanent(p) || !errors.Is(p, base) {
		t.Fatal("Permanent must be detectable and unwrap to the cause")
	}
}

func TestDefaultBackoffBounds(t *testing.T) {
	for attempt := 1; attempt <= 20; attempt++ {
		d := DefaultBackoff(attempt)
		if d <= 0 || d > 5*time.Minute {
			t.Fatalf("attempt %d: backoff %v out of (0, 5m]", attempt, d)
		}
	}
}

func TestNormalizeFillsDefaults(t *testing.T) {
	o := ConsumeOptions{Queue: "q"}.Normalize()
	if o.Concurrency != 1 || o.MaxAttempts != 5 || o.VisibilityTimeout != 5*time.Minute || o.Backoff == nil {
		t.Fatalf("defaults not applied: %+v", o)
	}
}
