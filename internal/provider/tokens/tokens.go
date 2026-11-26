// Package tokens caches a provider's access token: minted once for every caller, reused
// until a minute before it expires, and, when the provider refuses the credential,
// refused locally for a minute so a broadcast does not ask once per device.
package tokens

import (
	"context"
	"errors"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/rezify-labs/rezify/internal/provider"
)

// ErrRefused is what Mint returns when the provider refused the credential itself.
var ErrRefused = errors.New("the provider refused the credential")

// RefusedFor is how long a refused credential fails without asking again.
const RefusedFor = time.Minute

// FailedFor is how long another failed mint (5xx, timeout) is answered without asking
// again, so a broadcast does not ask once per round of sends.
const FailedFor = 5 * time.Second

// mintTimeout bounds one mint, which runs on after the caller that started it gives up.
const mintTimeout = 15 * time.Second

// Cache holds one credential's access token. Mint and Now are set before first use.
type Cache struct {
	Mint func(ctx context.Context) (token string, expires time.Time, err error)
	Now  func() time.Time // nil: time.Now
	// FailedFor overrides FailedFor, for providers that limit token requests per day.
	FailedFor time.Duration

	fetch   singleflight.Group
	mu      sync.Mutex
	token   string
	expires time.Time
	minted  time.Time
	refused time.Time
	failed  time.Time
	failErr error
}

type minted struct {
	token string
	at    time.Time
}

func (c *Cache) now() time.Time {
	if c.Now == nil {
		return time.Now()
	}
	return c.Now()
}

// Get returns the token and when it was minted. Minting happens once for all callers,
// outside the lock, and each caller stops waiting when its own ctx ends.
func (c *Cache) Get(ctx context.Context) (string, time.Time, error) {
	c.mu.Lock()
	now := c.now()
	if !c.refused.IsZero() && now.Sub(c.refused) < RefusedFor {
		c.mu.Unlock()
		return "", time.Time{}, ErrRefused
	}
	failedFor := FailedFor
	if c.FailedFor > 0 {
		failedFor = c.FailedFor
	}
	if !c.failed.IsZero() && now.Sub(c.failed) < failedFor {
		err := c.failErr
		c.mu.Unlock()
		return "", time.Time{}, err
	}
	if c.token != "" && now.Before(c.renewAt()) {
		tok, at := c.token, c.minted
		c.mu.Unlock()
		return tok, at, nil
	}
	c.mu.Unlock()
	ch := c.fetch.DoChan("token", func() (any, error) {
		// A flight that ended between this caller's check and now may have stored one.
		c.mu.Lock()
		if c.token != "" && c.now().Before(c.renewAt()) {
			m := minted{token: c.token, at: c.minted}
			c.mu.Unlock()
			return m, nil
		}
		c.mu.Unlock()
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), mintTimeout)
		defer cancel()
		at := c.now()
		tok, expires, err := c.Mint(ctx)
		c.mu.Lock()
		defer c.mu.Unlock()
		switch {
		case errors.Is(err, ErrRefused):
			c.refused = c.now()
		case err != nil:
			c.failed, c.failErr = c.now(), err
		}
		if err != nil {
			return nil, err
		}
		c.token, c.minted, c.expires = tok, at, expires
		return minted{token: tok, at: at}, nil
	})
	select {
	case <-ctx.Done():
		return "", time.Time{}, ctx.Err()
	case r := <-ch:
		if r.Err != nil {
			return "", time.Time{}, r.Err
		}
		m := r.Val.(minted) //nolint:forcetypeassert // the flight returns only minted
		return m.token, m.at, nil
	}
}

// renewAt is a minute before expiry, or half way through a token valid for under two.
func (c *Cache) renewAt() time.Time {
	life := c.expires.Sub(c.minted)
	return c.expires.Add(-min(time.Minute, life/2))
}

// Refuse drops token, if it is still the cached one, and refuses the credential for
// RefusedFor: the provider refused a token it had just issued.
func (c *Cache) Refuse(token string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token == token {
		c.token = ""
		c.refused = c.now()
	}
}

// Refused answers a send the provider refused for its access token (a 401 or the
// provider's own code), given when the token was minted and whether the credential has
// delivered:
//   - not yet delivered: a token refused within a minute of minting means the credential
//     may not send, so it is refused for RefusedFor; an older one may have expired early,
//     so it is forgotten and the send retried;
//   - delivered: the credential works, so the answer may be about this device, and anyone
//     can register one. A fresh token fails only this send and is kept; an older one is
//     forgotten and the send retried, which costs at most one mint, since the next token
//     is fresh.
func (c *Cache) Refused(token string, minted time.Time, trusted bool, detail string) provider.Result {
	fresh := c.now().Sub(minted) < time.Minute
	switch {
	case fresh && trusted:
		return provider.Result{Class: provider.Credential, Detail: detail}
	case fresh:
		c.Refuse(token)
		return provider.Result{Class: provider.Credential, Detail: detail}
	default:
		c.Forget(token)
		return provider.Result{Class: provider.Retryable, Detail: detail}
	}
}

// Forget drops token if it is still the cached one, so the next Get mints another.
func (c *Cache) Forget(token string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token == token {
		c.token = ""
	}
}
