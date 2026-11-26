package tokens

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestMintsOnceAndReusesUntilAMinuteBeforeExpiry(t *testing.T) {
	now := time.Now()
	var mints atomic.Int32
	c := &Cache{Now: func() time.Time { return now }, Mint: func(context.Context) (string, time.Time, error) {
		mints.Add(1)
		return "tok", now.Add(time.Hour), nil
	}}
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if tok, _, err := c.Get(context.Background()); err != nil || tok != "tok" {
				t.Errorf("get: %q %v", tok, err)
			}
		}()
	}
	wg.Wait()
	if mints.Load() != 1 {
		t.Fatalf("%d mints for 20 callers, want 1", mints.Load())
	}
	now = now.Add(58 * time.Minute)
	_, _, _ = c.Get(context.Background())
	if mints.Load() != 1 {
		t.Fatal("renewed too early")
	}
	now = now.Add(90 * time.Second)
	_, _, _ = c.Get(context.Background())
	if mints.Load() != 2 {
		t.Fatal("not renewed a minute before expiry")
	}
}

func TestRefusalIsRememberedForAMinute(t *testing.T) {
	now := time.Now()
	var mints atomic.Int32
	c := &Cache{Now: func() time.Time { return now }, Mint: func(context.Context) (string, time.Time, error) {
		mints.Add(1)
		return "", time.Time{}, ErrRefused
	}}
	for range 10 {
		if _, _, err := c.Get(context.Background()); !errors.Is(err, ErrRefused) {
			t.Fatalf("err = %v", err)
		}
	}
	if mints.Load() != 1 {
		t.Fatalf("%d mints, want 1", mints.Load())
	}
	now = now.Add(61 * time.Second)
	_, _, _ = c.Get(context.Background())
	if mints.Load() != 2 {
		t.Fatal("not asked again after a minute")
	}
}

func TestForgetDropsOnlyThatToken(t *testing.T) {
	n := 0
	c := &Cache{Mint: func(context.Context) (string, time.Time, error) {
		n++
		return string(rune('a' + n)), time.Now().Add(time.Hour), nil
	}}
	tok, _, _ := c.Get(context.Background())
	c.Forget("other")
	if again, _, _ := c.Get(context.Background()); again != tok {
		t.Fatal("forgetting another token dropped this one")
	}
	c.Forget(tok)
	if again, _, _ := c.Get(context.Background()); again == tok {
		t.Fatal("a forgotten token was reused")
	}
}

// A transient failure (5xx, timeout) is remembered briefly, so a broadcast does not ask
// the token endpoint once per round of sends; it is not a refusal.
func TestTransientFailureIsRememberedBriefly(t *testing.T) {
	now := time.Now()
	var mints atomic.Int32
	c := &Cache{Now: func() time.Time { return now }, Mint: func(context.Context) (string, time.Time, error) {
		mints.Add(1)
		return "", time.Time{}, errors.New("timeout")
	}}
	for range 10 {
		if _, _, err := c.Get(context.Background()); err == nil || errors.Is(err, ErrRefused) {
			t.Fatalf("err = %v, want the transient error", err)
		}
	}
	if mints.Load() != 1 {
		t.Fatalf("%d mints, want 1", mints.Load())
	}
	now = now.Add(FailedFor + time.Second)
	_, _, _ = c.Get(context.Background())
	if mints.Load() != 2 {
		t.Fatal("not asked again after a transient failure")
	}
}

func TestRefuseStopsMinting(t *testing.T) {
	var mints atomic.Int32
	c := &Cache{Mint: func(context.Context) (string, time.Time, error) {
		mints.Add(1)
		return "tok", time.Now().Add(time.Hour), nil
	}}
	tok, _, _ := c.Get(context.Background())
	c.Refuse(tok)
	if _, _, err := c.Get(context.Background()); !errors.Is(err, ErrRefused) {
		t.Fatalf("err = %v, want refused", err)
	}
	if mints.Load() != 1 {
		t.Fatalf("%d mints, want 1", mints.Load())
	}
}

// A token valid for under two minutes is still reused for half its life, not minted per call.
func TestShortLivedTokenIsReused(t *testing.T) {
	now := time.Now()
	var mints atomic.Int32
	c := &Cache{Now: func() time.Time { return now }, Mint: func(context.Context) (string, time.Time, error) {
		mints.Add(1)
		return "tok", now.Add(30 * time.Second), nil
	}}
	for range 10 {
		_, _, _ = c.Get(context.Background())
	}
	if mints.Load() != 1 {
		t.Fatalf("%d mints for a 30s token, want 1", mints.Load())
	}
	now = now.Add(16 * time.Second)
	_, _, _ = c.Get(context.Background())
	if mints.Load() != 2 {
		t.Fatal("a short token was not renewed after half its life")
	}
}

func TestCallerStopsAtItsOwnDeadline(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	c := &Cache{Mint: func(context.Context) (string, time.Time, error) {
		<-release
		return "", time.Time{}, errors.New("late")
	}}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, _, err := c.Get(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v", err)
	}
	if time.Since(start) > time.Second {
		t.Fatal("waited past its deadline")
	}
}
