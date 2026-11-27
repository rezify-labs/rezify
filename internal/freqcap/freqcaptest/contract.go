// Package freqcaptest holds the contract every freqcap.Capper must pass.
package freqcaptest

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/rezify-labs/rezify/internal/freqcap"
)

// Run checks a capper. Environments are new per subtest, so cappers may share a backend.
func Run(t *testing.T, newCapper func(t *testing.T) freqcap.Capper) {
	t.Run("admits up to the count, then refuses", func(t *testing.T) { testCount(t, newCapper(t)) })
	t.Run("a notification seen again is admitted and not counted twice", func(t *testing.T) { testRedelivery(t, newCapper(t)) })
	t.Run("the window slides", func(t *testing.T) { testWindow(t, newCapper(t)) })
	t.Run("environments, categories and subscribers are independent", func(t *testing.T) { testIndependent(t, newCapper(t)) })
	t.Run("workflows of one category share the counter with their own windows", func(t *testing.T) { testSharedCategory(t, newCapper(t)) })
	t.Run("a short window's late send lives as long as the longest window needs it", func(t *testing.T) { testLateShortSend(t, newCapper(t)) })
	t.Run("concurrent notifications never exceed the count", func(t *testing.T) { testConcurrent(t, newCapper(t)) })
	t.Run("rejects an invalid cap or too many subscribers", func(t *testing.T) { testInvalid(t, newCapper(t)) })
}

func admit(t *testing.T, c freqcap.Capper, k freqcap.Key, cp freqcap.Cap, subs ...uuid.UUID) []uuid.UUID {
	t.Helper()
	refused, err := c.Admit(context.Background(), k, cp, subs)
	if err != nil {
		t.Fatal(err)
	}
	return refused
}

func newKey(env uuid.UUID, category string) freqcap.Key {
	return freqcap.Key{Env: env, Category: category, Notification: uuid.New()}
}

func testCount(t *testing.T, c freqcap.Capper) {
	env, a, b := uuid.New(), uuid.New(), uuid.New()
	cp := freqcap.Cap{Count: 2, Window: time.Hour}
	for i := range 2 {
		if r := admit(t, c, newKey(env, "promo"), cp, a); len(r) != 0 {
			t.Fatalf("notification %d of 2 refused", i+1)
		}
	}
	// One call decides each subscriber on their own: a is at the cap, b is not.
	if r := admit(t, c, newKey(env, "promo"), cp, a, b); !slices.Equal(r, []uuid.UUID{a}) {
		t.Fatalf("third notification refused %v; want only %v", r, a)
	}
	if r := admit(t, c, newKey(env, "promo"), cp); len(r) != 0 {
		t.Fatalf("no subscribers refused %v", r)
	}
}

func testRedelivery(t *testing.T, c freqcap.Capper) {
	env, a := uuid.New(), uuid.New()
	cp := freqcap.Cap{Count: 2, Window: time.Hour}
	k := newKey(env, "promo")
	for range 3 {
		if r := admit(t, c, k, cp, a); len(r) != 0 {
			t.Fatal("a redelivered notification was refused")
		}
	}
	if r := admit(t, c, newKey(env, "promo"), cp, a); len(r) != 0 {
		t.Fatal("redeliveries were counted: the second notification was refused")
	}
	if r := admit(t, c, newKey(env, "promo"), cp, a); len(r) != 1 {
		t.Fatal("the third notification was admitted")
	}
	// Refused once, a later notification is still checked afresh, and an admitted one
	// stays admitted.
	if r := admit(t, c, k, cp, a); len(r) != 0 {
		t.Fatal("the first notification, redelivered at the cap, was refused")
	}
}

func testWindow(t *testing.T, c freqcap.Capper) {
	env, a := uuid.New(), uuid.New()
	cp := freqcap.Cap{Count: 1, Window: 300 * time.Millisecond}
	if r := admit(t, c, newKey(env, "promo"), cp, a); len(r) != 0 {
		t.Fatal("first refused")
	}
	if r := admit(t, c, newKey(env, "promo"), cp, a); len(r) != 1 {
		t.Fatal("second, inside the window, admitted")
	}
	time.Sleep(350 * time.Millisecond)
	if r := admit(t, c, newKey(env, "promo"), cp, a); len(r) != 0 {
		t.Fatal("refused after the window passed")
	}
}

func testIndependent(t *testing.T, c freqcap.Capper) {
	env, other, a, b := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	cp := freqcap.Cap{Count: 1, Window: time.Hour}
	admit(t, c, newKey(env, "promo"), cp, a)
	for name, k := range map[string]freqcap.Key{
		"another category":    newKey(env, "news"),
		"another environment": newKey(other, "promo"),
	} {
		if r := admit(t, c, k, cp, a); len(r) != 0 {
			t.Errorf("%s shares the counter", name)
		}
	}
	if r := admit(t, c, newKey(env, "promo"), cp, b); len(r) != 0 {
		t.Error("another subscriber shares the counter")
	}
}

func testSharedCategory(t *testing.T, c freqcap.Capper) {
	env, a := uuid.New(), uuid.New()
	short := freqcap.Cap{Count: 1, Window: 200 * time.Millisecond}
	long := freqcap.Cap{Count: 2, Window: time.Hour}
	admit(t, c, newKey(env, "promo"), long, a)
	if r := admit(t, c, newKey(env, "promo"), short, a); len(r) != 1 {
		t.Fatal("a short-window workflow ignored a send of the same category")
	}
	time.Sleep(250 * time.Millisecond)
	if r := admit(t, c, newKey(env, "promo"), short, a); len(r) != 0 {
		t.Fatal("short window: refused after its window passed")
	}
	// The long window still sees both sends.
	if r := admit(t, c, newKey(env, "promo"), long, a); len(r) != 1 {
		t.Fatal("long window: the short workflow's send was not counted")
	}
}

func testConcurrent(t *testing.T, c freqcap.Capper) {
	env, a := uuid.New(), uuid.New()
	cp := freqcap.Cap{Count: 5, Window: time.Hour}
	var admitted atomic.Int32
	var wg sync.WaitGroup
	for range 40 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := c.Admit(context.Background(), newKey(env, "promo"), cp, []uuid.UUID{a})
			if err != nil {
				t.Error(err)
				return
			}
			if len(r) == 0 {
				admitted.Add(1)
			}
		}()
	}
	wg.Wait()
	if n := admitted.Load(); n != 5 {
		t.Fatalf("admitted %d of 40 concurrent notifications; want exactly 5", n)
	}
}

func testInvalid(t *testing.T, c freqcap.Capper) {
	k := newKey(uuid.New(), "promo")
	for _, cp := range []freqcap.Cap{
		{Count: 0, Window: time.Hour},
		{Count: freqcap.MaxCount + 1, Window: time.Hour},
		{Count: 1, Window: 0},
		{Count: 1, Window: freqcap.MaxWindow + time.Second},
	} {
		if _, err := c.Admit(context.Background(), k, cp, []uuid.UUID{uuid.New()}); err == nil {
			t.Errorf("cap %+v accepted", cp)
		}
	}
	too := make([]uuid.UUID, freqcap.MaxSubscribers+1)
	for i := range too {
		too[i] = uuid.New()
	}
	if _, err := c.Admit(context.Background(), k, freqcap.Cap{Count: 1, Window: time.Hour}, too); err == nil {
		t.Error("more than MaxSubscribers accepted")
	}
}

// A long-window send sets the counter's life; a short-window send near its end must not
// vanish with it while the long window still covers it (the review's case, scaled down).
func testLateShortSend(t *testing.T, c freqcap.Capper) {
	env, a := uuid.New(), uuid.New()
	long := freqcap.Cap{Count: 1, Window: time.Second}
	short := freqcap.Cap{Count: 5, Window: 100 * time.Millisecond}
	admit(t, c, newKey(env, "promo"), long, a)
	time.Sleep(600 * time.Millisecond)
	if r := admit(t, c, newKey(env, "promo"), short, a); len(r) != 0 {
		t.Fatal("short send refused")
	}
	time.Sleep(500 * time.Millisecond) // the first send is out of the long window; the short one is not
	if r := admit(t, c, newKey(env, "promo"), long, a); len(r) != 1 {
		t.Fatal("long window admitted although the short send 500ms ago is inside its 1s window")
	}
}
