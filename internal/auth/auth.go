// Package auth issues and verifies service API keys.
//
// A key looks like rzf_live_<43 base62 chars> (production environments) or
// rzf_test_<...> (development environments). Only its SHA-256 is stored. The prefix
// lets secret scanners spot leaked keys, and a test key can never reach production.
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/rezify-labs/rezify/internal/store"
	"github.com/rezify-labs/rezify/internal/store/db"
)

const (
	livePrefix = "rzf_live_"
	testPrefix = "rzf_test_"
	secretLen  = 43 // 256 random bits in base62
	displayLen = 4  // secret characters kept in the display prefix
)

// Scopes a key can grant.
const (
	ScopeSend             = "notifications:send"
	ScopeSubscribersWrite = "subscribers:write"
	ScopeSubscribersRead  = "subscribers:read"
	ScopeTemplatesWrite   = "templates:write"
	ScopeAnalyticsRead    = "analytics:read"
	// ScopeWorkflowsCritical saves critical workflows, which ignore subscribers'
	// preferences: kept apart from templates:write so a key that edits copy cannot.
	ScopeWorkflowsCritical = "workflows:critical"
	// ScopeWebhooksWrite manages event webhook endpoints, which receive every event of
	// an environment.
	ScopeWebhooksWrite = "webhooks:write"
)

var knownScopes = []string{ScopeSend, ScopeSubscribersWrite, ScopeSubscribersRead, ScopeTemplatesWrite, ScopeAnalyticsRead, ScopeWorkflowsCritical, ScopeWebhooksWrite}

// ErrUnauthenticated is the only error a caller sees for a bad key. Unknown, revoked,
// expired and malformed keys are indistinguishable from outside.
var ErrUnauthenticated = errors.New("auth: invalid or expired API key")

// ErrBadKeyRequest marks CreateKey's rule failures, whose messages are safe to show;
// any other CreateKey error is the database's.
var ErrBadKeyRequest = errors.New("auth")

// ErrKeyNotFound is RevokeKey's answer for a key that is missing or already revoked.
var ErrKeyNotFound = errors.New("auth: key not found or already revoked")

func badKeyRequest(msg string) error { return fmt.Errorf("%w: %s", ErrBadKeyRequest, msg) }

// NewKey returns a new key (show it once), its SHA-256 and the prefix that identifies
// it in the dashboard.
func NewKey(live bool) (key string, hash [32]byte, display string) {
	prefix := testPrefix
	if live {
		prefix = livePrefix
	}
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	secret := new(big.Int).SetBytes(b).Text(62)
	secret = strings.Repeat("0", secretLen-len(secret)) + secret
	key = prefix + secret
	return key, sha256.Sum256([]byte(key)), key[:len(prefix)+displayLen]
}

// NewPublicKey returns an environment's public key for client SDKs. It is not a secret:
// it only names the environment; client calls also need identity verification.
func NewPublicKey(production bool) string {
	prefix := "pk_test_"
	if production {
		prefix = "pk_live_"
	}
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return prefix + new(big.Int).SetBytes(b).Text(62)
}

// HashKey checks a key's shape and returns its hash and whether it is a live key.
func HashKey(key string) (hash [32]byte, live bool, err error) {
	var secret string
	switch {
	case strings.HasPrefix(key, livePrefix):
		live, secret = true, key[len(livePrefix):]
	case strings.HasPrefix(key, testPrefix):
		secret = key[len(testPrefix):]
	default:
		return hash, false, ErrUnauthenticated
	}
	if len(secret) != secretLen {
		return hash, false, ErrUnauthenticated
	}
	for _, c := range secret {
		if (c < '0' || c > '9') && (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') {
			return hash, false, ErrUnauthenticated
		}
	}
	return sha256.Sum256([]byte(key)), live, nil
}

// Principal is an authenticated service key.
type Principal struct {
	KeyID     uuid.UUID
	ServiceID uuid.UUID
	EnvIDs    []uuid.UUID
	Scopes    []string
	Lane      string // "any", "transactional" or "bulk"
	Live      bool
}

// CanUse reports whether the key may act on env with scope.
func (p Principal) CanUse(env uuid.UUID, scope string) bool {
	return slices.Contains(p.EnvIDs, env) && slices.Contains(p.Scopes, scope)
}

// Authenticator issues, verifies and revokes keys.
type Authenticator struct {
	st      *store.Store
	now     func() time.Time
	misses  *missCache
	lookups atomic.Int64 // database reads, for tests
}

// New returns an Authenticator backed by st.
func New(st *store.Store) *Authenticator {
	return &Authenticator{st: st, now: time.Now, misses: newMissCache(100_000, 30*time.Second)}
}

// missCache remembers keys that failed recently (unknown, revoked, expired), so a flood of
// bad keys costs memory lookups instead of database transactions. A key that fails stays
// failed: revocation and expiry are permanent, and an unknown 256-bit key is never issued.
type missCache struct {
	mu    sync.Mutex
	max   int
	ttl   time.Duration
	until map[[32]byte]time.Time
}

func newMissCache(max int, ttl time.Duration) *missCache {
	return &missCache{max: max, ttl: ttl, until: map[[32]byte]time.Time{}}
}

func (m *missCache) has(h [32]byte, now time.Time) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, ok := m.until[h]
	return ok && now.Before(t)
}

func (m *missCache) add(h [32]byte, now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.until) >= m.max { // bounded: start over rather than grow without limit
		clear(m.until)
	}
	m.until[h] = now.Add(m.ttl)
}

// Authenticate verifies a raw key from a request.
func (a *Authenticator) Authenticate(ctx context.Context, raw string) (Principal, error) {
	hash, live, err := HashKey(raw)
	if err != nil {
		return Principal{}, ErrUnauthenticated
	}
	now := a.now()
	if a.misses.has(hash, now) {
		return Principal{}, ErrUnauthenticated
	}
	a.lookups.Add(1)
	var row db.ApiKey
	valid := false
	// Revoked, expired and unknown keys all cost exactly one read, so response timing does
	// not reveal which one a caller holds; only a valid key is touched.
	err = a.st.Admin(ctx, func(q *db.Queries) error {
		var err error
		if row, err = q.GetAPIKeyByHash(ctx, hash[:]); err != nil {
			return err
		}
		valid = row.RevokedAt == nil && (row.ExpiresAt == nil || a.now().Before(*row.ExpiresAt)) && row.Live == live
		if !valid {
			return nil
		}
		return q.TouchAPIKey(ctx, row.ID)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		a.misses.add(hash, now)
		return Principal{}, ErrUnauthenticated
	}
	if err != nil {
		return Principal{}, fmt.Errorf("auth: verify key: %w", err)
	}
	if !valid {
		a.misses.add(hash, now)
		return Principal{}, ErrUnauthenticated
	}
	return Principal{KeyID: row.ID, ServiceID: row.ServiceID, EnvIDs: row.EnvIds, Scopes: row.Scopes, Lane: row.Lane, Live: row.Live}, nil
}

// CreateKeyRequest describes a key to issue.
type CreateKeyRequest struct {
	ServiceID uuid.UUID
	EnvIDs    []uuid.UUID
	Scopes    []string
	Lane      string // empty means "any"
	ExpiresAt *time.Time
	Actor     string // who issued it, for the audit log
}

// CreateKey issues a key and records it in the audit log. All environments must be of
// one kind: production gets a live key, development a test key.
func (a *Authenticator) CreateKey(ctx context.Context, r CreateKeyRequest) (string, db.ApiKey, error) {
	if r.Lane == "" {
		r.Lane = "any"
	}
	switch {
	case len(r.EnvIDs) == 0:
		return "", db.ApiKey{}, badKeyRequest("a key needs at least one environment")
	case len(r.Scopes) == 0:
		return "", db.ApiKey{}, badKeyRequest("a key needs at least one scope")
	case r.Lane != "any" && r.Lane != "transactional" && r.Lane != "bulk":
		return "", db.ApiKey{}, badKeyRequest("lane must be any, transactional or bulk")
	case r.ExpiresAt != nil && !r.ExpiresAt.After(a.now()):
		return "", db.ApiKey{}, badKeyRequest("expiry must be in the future")
	case r.Actor == "":
		return "", db.ApiKey{}, badKeyRequest("the issuing actor is required for the audit log")
	}
	for _, s := range r.Scopes {
		if !slices.Contains(knownScopes, s) {
			return "", db.ApiKey{}, badKeyRequest(fmt.Sprintf("unknown scope %q", s))
		}
	}
	r.Scopes = slices.Compact(slices.Sorted(slices.Values(r.Scopes)))
	r.EnvIDs = slices.Clone(r.EnvIDs)
	slices.SortFunc(r.EnvIDs, func(x, y uuid.UUID) int { return strings.Compare(x.String(), y.String()) })
	r.EnvIDs = slices.Compact(r.EnvIDs)

	var key string
	var row db.ApiKey
	err := a.st.Admin(ctx, func(q *db.Queries) error {
		kinds, err := q.GetEnvironmentKinds(ctx, r.EnvIDs)
		if err != nil {
			return err
		}
		if len(kinds) != len(r.EnvIDs) {
			return badKeyRequest("unknown environment")
		}
		live := kinds[0].Kind == "production"
		for _, k := range kinds {
			if (k.Kind == "production") != live {
				return badKeyRequest("one key cannot cover both development and production environments")
			}
		}
		var hash [32]byte
		var display string
		key, hash, display = NewKey(live)
		row, err = q.CreateAPIKey(ctx, db.CreateAPIKeyParams{
			ID: uuid.Must(uuid.NewV7()), ServiceID: r.ServiceID, KeyHash: hash[:], DisplayPrefix: display,
			Live: live, EnvIds: r.EnvIDs, Scopes: r.Scopes, Lane: r.Lane, ExpiresAt: r.ExpiresAt,
		})
		if err != nil {
			return err
		}
		meta, _ := json.Marshal(map[string]any{
			"service_id": r.ServiceID, "display_prefix": display, "env_ids": r.EnvIDs, "scopes": r.Scopes, "lane": r.Lane,
		})
		return q.AppendAudit(ctx, db.AppendAuditParams{
			ID: uuid.Must(uuid.NewV7()), ActorType: "member", ActorID: r.Actor,
			Action: "api_key.created", Target: "api_key:" + row.ID.String(), Meta: meta,
		})
	})
	if err != nil {
		return "", db.ApiKey{}, err
	}
	return key, row, nil
}

// RevokeKey revokes a key at once and records it in the audit log.
func (a *Authenticator) RevokeKey(ctx context.Context, keyID uuid.UUID, actor string) error {
	return a.st.Admin(ctx, func(q *db.Queries) error {
		n, err := q.RevokeAPIKey(ctx, keyID)
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrKeyNotFound
		}
		return q.AppendAudit(ctx, db.AppendAuditParams{
			ID: uuid.Must(uuid.NewV7()), ActorType: "member", ActorID: actor,
			Action: "api_key.revoked", Target: "api_key:" + keyID.String(), Meta: json.RawMessage(`{}`),
		})
	})
}
