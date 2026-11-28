// Package webhooks manages event webhook endpoints and their signing secrets (spec 4.1).
// Secrets are sealed with the master keys and shown only when made; a rotation keeps
// the previous one signing for an overlap, so receivers switch without losing events.
// Every request is signed with each valid secret:
//
//	Rezify-Signature: t=<unix seconds>,v1=<hex HMAC-SHA256(secret, t + "." + body)>[,v1=...]
package webhooks

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/rezify-labs/rezify/internal/secrets"
	"github.com/rezify-labs/rezify/internal/store"
	"github.com/rezify-labs/rezify/internal/store/db"
)

// Events an endpoint can subscribe to. delivery.opened arrives with open tracking.
const (
	EventNotificationAccepted = "notification.accepted"
	EventDeliverySent         = "delivery.sent"
	EventDeliveryFailed       = "delivery.failed"
	EventDeviceInvalidated    = "device.invalidated"
	EventDeliveryOpened       = "delivery.opened"
)

// Events lists them all.
var Events = []string{EventNotificationAccepted, EventDeliverySent, EventDeliveryFailed, EventDeviceInvalidated, EventDeliveryOpened}

const (
	// SecretPrefix marks webhook secrets, so secret scanners can find leaks.
	SecretPrefix = "rzf_whsec_" //nolint:gosec // a prefix, not a credential
	// MaxEndpoints bounds an environment's endpoints, and so every event's fan-out.
	MaxEndpoints = 20
	// MaxOverlap bounds how long a rotated secret keeps signing.
	MaxOverlap = 7 * 24 * time.Hour
	// Tolerance is how far a signature's timestamp may be from the receiver's clock.
	Tolerance = 5 * time.Minute
)

var (
	// ErrNotFound means the environment has no such endpoint.
	ErrNotFound = errors.New("webhooks: no such endpoint")
	// ErrTooMany means the environment already has MaxEndpoints.
	ErrTooMany = fmt.Errorf("webhooks: an environment can have at most %d endpoints", MaxEndpoints)
	// ErrIncomplete reports that some secrets could not be re-wrapped; keep the old key.
	ErrIncomplete = errors.New("webhooks: some secrets could not be re-wrapped")
)

// Service creates endpoints and rotates, loads and re-wraps their secrets.
type Service struct {
	st   *store.Store
	keys *secrets.KeyRing
}

// New returns a Service.
func New(st *store.Store, keys *secrets.KeyRing) *Service { return &Service{st: st, keys: keys} }

// ValidEvents checks a subscription: 1 to 5 known events, each once.
func ValidEvents(events []string) error {
	if len(events) == 0 || len(events) > len(Events) {
		return errors.New("webhooks: subscribe to 1 to 5 events")
	}
	seen := map[string]bool{}
	for _, e := range events {
		if !slices.Contains(Events, e) {
			return fmt.Errorf("webhooks: unknown event %q", e)
		}
		if seen[e] {
			return fmt.Errorf("webhooks: event %q listed twice", e)
		}
		seen[e] = true
	}
	return nil
}

// aad ties a sealed secret to its environment and row, so it cannot be moved.
func aad(env, id uuid.UUID) []byte {
	return []byte("webhook_secrets|" + env.String() + "|" + id.String())
}

func newSecret() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return SecretPrefix + new(big.Int).SetBytes(b).Text(62)
}

func (s *Service) addSecret(ctx context.Context, q *db.Queries, env, endpoint uuid.UUID) (string, error) {
	secret := newSecret()
	id := uuid.Must(uuid.NewV7())
	sealed, err := s.keys.Seal([]byte(secret), aad(env, id))
	if err != nil {
		return "", err
	}
	return secret, q.InsertWebhookSecret(ctx, db.InsertWebhookSecretParams{
		ID: id, EnvID: env, EndpointID: endpoint, Sealed: sealed, KeyVersion: int32(s.keys.Current()), //nolint:gosec // versions are small
	})
}

// audit records an action; actor is "kind:id" ("service:…", "member:…"), or a bare id
// taken as a service.
func audit(ctx context.Context, q *db.Queries, env uuid.UUID, actor, action string, endpoint uuid.UUID, meta map[string]any) error {
	m, _ := json.Marshal(meta)
	kind, id, ok := strings.Cut(actor, ":")
	if !ok {
		kind, id = "service", actor
	}
	return q.AppendAudit(ctx, db.AppendAuditParams{
		ID: uuid.Must(uuid.NewV7()), ActorType: kind, ActorID: id, Action: action,
		Target: "webhook_endpoint:" + endpoint.String(), EnvID: &env, Meta: m,
	})
}

// Create stores an endpoint and returns it with its first secret, which is shown only
// now. The URL must already have passed the egress guard.
func (s *Service) Create(ctx context.Context, env uuid.UUID, url string, events []string, description, actor string) (db.WebhookEndpoint, string, error) {
	var ep db.WebhookEndpoint
	if err := ValidEvents(events); err != nil {
		return ep, "", err
	}
	var secret string
	err := s.st.InEnv(ctx, env, func(q *db.Queries) error {
		if err := q.LockWebhookEndpoints(ctx, env.String()); err != nil {
			return err
		}
		n, err := q.CountWebhookEndpoints(ctx, env)
		if err != nil {
			return err
		}
		if n >= MaxEndpoints {
			return ErrTooMany
		}
		if ep, err = q.InsertWebhookEndpoint(ctx, db.InsertWebhookEndpointParams{
			ID: uuid.Must(uuid.NewV7()), EnvID: env, Url: url, Events: events, Description: description,
		}); err != nil {
			return err
		}
		if secret, err = s.addSecret(ctx, q, env, ep.ID); err != nil {
			return err
		}
		return audit(ctx, q, env, actor, "webhook_endpoint.created", ep.ID, map[string]any{"url": RedactURL(url), "events": events})
	})
	return ep, secret, err
}

// Rotate makes a new secret for an endpoint and returns it; this is the only time it is
// shown. The previous one keeps signing for overlap (0 ends it at once), never longer
// than it already would, and any older one stops now.
func (s *Service) Rotate(ctx context.Context, env, endpoint uuid.UUID, overlap time.Duration, actor string) (string, error) {
	if overlap < 0 || overlap > MaxOverlap {
		return "", errors.New("webhooks: the overlap must be between 0 and 7 days")
	}
	var secret string
	err := s.st.InEnv(ctx, env, func(q *db.Queries) error {
		// The row lock orders concurrent rotations: each sees the secret the last added.
		if _, err := q.LockWebhookEndpoint(ctx, db.LockWebhookEndpointParams{EnvID: env, ID: endpoint}); errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		} else if err != nil {
			return err
		}
		if err := q.ExpireWebhookSecrets(ctx, db.ExpireWebhookSecretsParams{EnvID: env, EndpointID: endpoint, Until: time.Now().Add(overlap)}); err != nil {
			return err
		}
		if err := q.DeleteExpiredWebhookSecrets(ctx, db.DeleteExpiredWebhookSecretsParams{EnvID: env, EndpointID: endpoint}); err != nil {
			return err
		}
		var err error
		if secret, err = s.addSecret(ctx, q, env, endpoint); err != nil {
			return err
		}
		return audit(ctx, q, env, actor, "webhook_secret.rotated", endpoint, map[string]any{"overlap_seconds": int64(overlap.Seconds())})
	})
	return secret, err
}

// Secrets returns an endpoint's valid secrets, newest first. One that cannot be opened
// (tampered, or under a retired master key) is left out; Rotate replaces it.
func (s *Service) Secrets(ctx context.Context, env, endpoint uuid.UUID) ([][]byte, error) {
	var rows []db.ListValidWebhookSecretsRow
	if err := s.st.InEnv(ctx, env, func(q *db.Queries) error {
		var err error
		rows, err = q.ListValidWebhookSecrets(ctx, db.ListValidWebhookSecretsParams{EnvID: env, EndpointID: endpoint})
		return err
	}); err != nil {
		return nil, err
	}
	out := make([][]byte, 0, len(rows))
	for _, r := range rows {
		if p, err := s.keys.Open(r.Sealed, aad(env, r.ID)); err == nil {
			out = append(out, p)
		}
	}
	return out, nil
}

// Rewrap moves every secret onto the current master key and returns how many changed.
// One that cannot be opened is skipped and reported through ErrIncomplete.
func (s *Service) Rewrap(ctx context.Context, actor string) (int, error) {
	var envs []uuid.UUID
	if err := s.st.Admin(ctx, func(q *db.Queries) error {
		var err error
		envs, err = q.ListEnvironmentIDs(ctx)
		return err
	}); err != nil {
		return 0, err
	}
	current := int32(s.keys.Current()) //nolint:gosec // versions are small
	total, failed := 0, 0
	for _, env := range envs {
		done, bad := 0, 0
		err := s.st.InEnv(ctx, env, func(q *db.Queries) error {
			done, bad = 0, 0
			rows, err := q.ListWebhookSecretsNeedingRewrap(ctx, db.ListWebhookSecretsNeedingRewrapParams{EnvID: env, CurrentVersion: current})
			if err != nil {
				return err
			}
			for _, r := range rows {
				sealed, changed, err := s.keys.Rewrap(r.Sealed, aad(env, r.ID))
				if err != nil {
					bad++
					continue
				}
				if !changed {
					continue
				}
				n, err := q.RewrapWebhookSecret(ctx, db.RewrapWebhookSecretParams{ID: r.ID, Sealed: sealed, KeyVersion: current, OldSealed: r.Sealed})
				if err != nil {
					return err
				}
				done += int(n)
			}
			if done == 0 {
				return nil
			}
			m, _ := json.Marshal(map[string]any{"rewrapped_webhook_secrets": done, "to_version": current})
			return q.AppendAudit(ctx, db.AppendAuditParams{
				ID: uuid.Must(uuid.NewV7()), ActorType: "system", ActorID: actor,
				Action: "master_key.rotated", Target: "master_key", EnvID: &env, Meta: m,
			})
		})
		if err != nil {
			return total, err
		}
		total += done
		failed += bad
	}
	if failed > 0 {
		return total, ErrIncomplete
	}
	return total, nil
}

// RedactURL drops a URL's query, where receivers sometimes put a token, for the audit
// log.
func RedactURL(raw string) string {
	if i := strings.IndexByte(raw, '?'); i >= 0 {
		return raw[:i] + "?…"
	}
	return raw
}

func mac(secret []byte, ts int64, body []byte) string {
	m := hmac.New(sha256.New, secret)
	m.Write([]byte(strconv.FormatInt(ts, 10)))
	m.Write([]byte("."))
	m.Write(body)
	return hex.EncodeToString(m.Sum(nil))
}

// Sign returns the Rezify-Signature header for body sent at t: one v1 per secret.
func Sign(secrets [][]byte, t time.Time, body []byte) string {
	ts := t.Unix()
	var b strings.Builder
	b.WriteString("t=" + strconv.FormatInt(ts, 10))
	for _, s := range secrets {
		b.WriteString(",v1=" + mac(s, ts, body))
	}
	return b.String()
}

// Verify checks a Rezify-Signature header the way a receiver should: the timestamp
// within Tolerance of now, and any v1 matching secret (constant-time).
func Verify(secret []byte, header string, body []byte, now time.Time) error {
	var ts int64 = -1
	var sigs []string
	for _, part := range strings.Split(header, ",") {
		k, v, ok := strings.Cut(part, "=")
		switch {
		case !ok:
			return errors.New("webhooks: malformed signature header")
		case k == "t":
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil {
				return errors.New("webhooks: malformed timestamp")
			}
			ts = n
		case k == "v1":
			sigs = append(sigs, v)
		}
	}
	if ts < 0 || len(sigs) == 0 {
		return errors.New("webhooks: malformed signature header")
	}
	if d := now.Sub(time.Unix(ts, 0)); d > Tolerance || d < -Tolerance {
		return errors.New("webhooks: timestamp outside the tolerance")
	}
	want := mac(secret, ts, body)
	for _, s := range sigs {
		if hmac.Equal([]byte(s), []byte(want)) {
			return nil
		}
	}
	return errors.New("webhooks: no matching signature")
}
