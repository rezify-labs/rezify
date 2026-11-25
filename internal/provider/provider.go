// Package provider defines how Rezify talks to push providers (spec 5.5): one Sender per
// provider, each turning a provider's answer into one of a few classes that decide what
// the provider worker does next.
package provider

import (
	"context"
	"time"

	"github.com/rezify-labs/rezify/internal/pipeline"
)

// Class is what an answer means for the delivery (spec 5.5, error classes).
type Class int

// The classes.
const (
	Sent       Class = iota // accepted by the provider
	Retryable               // 429, 5xx, timeout: try again later, honouring RetryAfter
	Invalid                 // the token is gone: deactivate the device, never retry
	BadRequest              // the message itself was refused: retrying cannot help
	Credential              // our credential was refused: nothing for this env will work
)

func (c Class) String() string {
	names := [...]string{"sent", "retryable", "invalid", "bad_request", "credential"}
	if c < 0 || int(c) >= len(names) {
		return "internal"
	}
	return names[c]
}

// Result is a provider's answer to one send.
type Result struct {
	Class      Class
	MessageID  string        // the provider's id, when Sent
	RetryAfter time.Duration // when Retryable and the provider said how long
	Detail     string        // a short, non-secret reason for logs; never the token
}

// Target is one device to send to.
type Target struct {
	Token         string
	Platform      string
	Transactional bool   // send with high priority
	CollapseID    string // the notification: a copy delivered twice replaces the first
}

// Sender sends one message to one device. It must be safe for concurrent use and must
// never log or return the token or the credential.
type Sender interface {
	Send(ctx context.Context, t Target, m pipeline.Message) Result
}

// Factory builds a Sender from an environment's stored credential (as uploaded).
type Factory func(credential []byte) (Sender, error)
