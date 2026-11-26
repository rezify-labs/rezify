// Package providertest is the contract every token-based push provider passes, run
// against its fake in test/fakeproviders: sends succeed, failures and throttling are
// retried, a gone token is trusted only once the credential has delivered, a caller's
// deadline holds, concurrent sends are safe, and no result ever holds a secret.
package providertest

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rezify-labs/rezify/internal/pipeline"
	"github.com/rezify-labs/rezify/internal/provider"
	"github.com/rezify-labs/rezify/test/fakeproviders"
)

// Fake is what the suite needs from a fake provider.
type Fake interface {
	MarkUnregistered(tokens ...string)
	MarkAuthRefused(tokens ...string)
	Stats() *fakeproviders.Stats
}

// Harness connects the suite to one provider.
type Harness struct {
	// New returns a fresh sender pointed at a fresh fake that behaves as b.
	New func(t *testing.T, b fakeproviders.Behavior) (provider.Sender, Fake)
	// Token returns the i-th device token the fake accepts.
	Token func(i int) string
	// Secrets are the credential's secrets: no result may contain them.
	Secrets []string
	// Message is a message the provider sends (some send only notifications).
	Message pipeline.Message
}

func (h Harness) send(ctx context.Context, s provider.Sender, token string) provider.Result {
	return s.Send(ctx, provider.Target{Token: token, Platform: "android", CollapseID: "notification-1"}, h.Message)
}

// Run runs the contract.
func Run(t *testing.T, h Harness) {
	t.Run("Sends", func(t *testing.T) {
		s, f := h.New(t, fakeproviders.Behavior{})
		for i := range 3 {
			if r := h.send(context.Background(), s, h.Token(i)); r.Class != provider.Sent || r.MessageID == "" {
				t.Fatalf("send %d: %+v, want sent with a message id", i, r)
			}
		}
		if n := f.Stats().Accepted.Load(); n != 3 {
			t.Fatalf("the fake accepted %d of 3", n)
		}
	})
	t.Run("GoneTokenTrustedOnlyAfterADelivery", func(t *testing.T) {
		s, f := h.New(t, fakeproviders.Behavior{})
		gone := h.Token(99)
		f.MarkUnregistered(gone)
		if r := h.send(context.Background(), s, gone); r.Class != provider.BadRequest {
			t.Fatalf("before any delivery: %+v, want a bad request (a wrong-app credential answers so for every device)", r)
		}
		if r := h.send(context.Background(), s, h.Token(1)); r.Class != provider.Sent {
			t.Fatalf("send: %+v", r)
		}
		if r := h.send(context.Background(), s, gone); r.Class != provider.Invalid {
			t.Fatalf("after a delivery: %+v, want invalid", r)
		}
	})
	// Once the credential has delivered it is known to work: an authentication error
	// answered for one device may be about that device, and anyone can register one, so
	// it must not stop the environment's other sends.
	t.Run("AuthRefusalForOneDeviceDoesNotStopOthers", func(t *testing.T) {
		s, f := h.New(t, fakeproviders.Behavior{})
		if r := h.send(context.Background(), s, h.Token(1)); r.Class != provider.Sent {
			t.Fatalf("send: %+v", r)
		}
		bad := h.Token(66)
		f.MarkAuthRefused(bad)
		for range 3 {
			if r := h.send(context.Background(), s, bad); r.Class == provider.Sent || r.Class == provider.Invalid {
				t.Fatalf("refused device: %+v", r)
			}
		}
		for i := range 5 {
			if r := h.send(context.Background(), s, h.Token(10+i)); r.Class != provider.Sent {
				t.Fatalf("another device after one was refused: %+v", r)
			}
		}
	})
	// A registered token that lists several devices (MiPush splits on commas) must never
	// be sent: it would reach every device listed.
	t.Run("TokenListingSeveralDevicesIsNotSent", func(t *testing.T) {
		s, f := h.New(t, fakeproviders.Behavior{})
		for _, tok := range []string{h.Token(1) + "," + h.Token(2), h.Token(1) + ";" + h.Token(2), h.Token(1) + " " + h.Token(2)} {
			if r := h.send(context.Background(), s, tok); r.Class == provider.Sent || r.Class == provider.Retryable {
				t.Fatalf("%q: %+v", tok, r)
			}
		}
		if n := f.Stats().Accepted.Load() + f.Stats().Rejected.Load() + f.Stats().Unregistered.Load(); n != 0 {
			t.Fatalf("%d requests reached the provider", n)
		}
	})
	t.Run("FailuresAreRetried", func(t *testing.T) {
		s, _ := h.New(t, fakeproviders.Behavior{FailureRate: 1})
		if r := h.send(context.Background(), s, h.Token(1)); r.Class != provider.Retryable {
			t.Fatalf("failure: %+v, want retryable", r)
		}
	})
	t.Run("ThrottlingIsRetried", func(t *testing.T) {
		s, _ := h.New(t, fakeproviders.Behavior{RatePerSec: 0.001, Burst: 1})
		h.send(context.Background(), s, h.Token(1))
		if r := h.send(context.Background(), s, h.Token(2)); r.Class != provider.Retryable {
			t.Fatalf("throttled: %+v, want retryable", r)
		}
	})
	t.Run("DeadlineHolds", func(t *testing.T) {
		s, _ := h.New(t, fakeproviders.Behavior{Latency: 5 * time.Second})
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		start := time.Now()
		if r := h.send(ctx, s, h.Token(1)); r.Class != provider.Retryable {
			t.Fatalf("past the deadline: %+v, want retryable", r)
		}
		if el := time.Since(start); el > 2*time.Second {
			t.Fatalf("a 200ms deadline took %v", el)
		}
	})
	t.Run("ConcurrentSends", func(t *testing.T) {
		s, f := h.New(t, fakeproviders.Behavior{})
		var wg sync.WaitGroup
		for i := range 50 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if r := h.send(context.Background(), s, h.Token(i)); r.Class != provider.Sent {
					t.Errorf("send %d: %+v", i, r)
				}
			}()
		}
		wg.Wait()
		if n := f.Stats().Accepted.Load(); n != 50 {
			t.Fatalf("the fake accepted %d of 50", n)
		}
	})
	t.Run("ResultsHoldNoSecrets", func(t *testing.T) {
		var results []provider.Result
		for _, b := range []fakeproviders.Behavior{{}, {FailureRate: 1}, {RatePerSec: 0.001, Burst: 1}} {
			s, f := h.New(t, b)
			gone := h.Token(77)
			f.MarkUnregistered(gone)
			for i := range 3 {
				results = append(results, h.send(context.Background(), s, gone), h.send(context.Background(), s, h.Token(i)))
			}
		}
		for i, r := range results {
			for _, secret := range append([]string{h.Token(77), h.Token(0), h.Token(1), h.Token(2)}, h.Secrets...) {
				if secret != "" && (strings.Contains(r.Detail, secret) || strings.Contains(r.MessageID, secret)) {
					t.Fatalf("result %d holds a secret or token: %+v", i, r)
				}
			}
		}
	})
}

// Token is a default token generator: distinct, provider-neutral, long enough to look real.
func Token(prefix string) func(int) string {
	return func(i int) string { return prefix + "-device-token-" + strconv.Itoa(i) + "-0123456789abcdef" }
}
