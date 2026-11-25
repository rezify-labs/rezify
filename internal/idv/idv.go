// Package idv implements identity verification for client SDK calls (spec 9.4). The
// developer's backend signs a subscriber's external id with the environment's secret:
//
//	hex(HMAC-SHA256(key = the whole secret string, message = external id))
//
// and the app sends that signature with its calls, so a user cannot claim another
// user's id. Secrets are sealed with the master keys and rotate with a grace period.
package idv

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math/big"
	"time"

	"github.com/google/uuid"

	"github.com/rezify-labs/rezify/internal/secrets"
	"github.com/rezify-labs/rezify/internal/store"
	"github.com/rezify-labs/rezify/internal/store/db"
)

// SecretPrefix marks identity verification secrets, so secret scanners can find leaks.
const SecretPrefix = "rzf_idv_" //nolint:gosec // a prefix, not a credential

// MaxGrace bounds how long a replaced secret may keep working.
const MaxGrace = 30 * 24 * time.Hour

// MaxValidSecrets is how many secrets can be valid at once: the current one and those
// still in grace. A rotation beyond that ends the oldest at once.
const MaxValidSecrets = 5

// ErrIncomplete reports that some secrets could not be re-wrapped (tampered, or sealed
// under a master key that is no longer configured); the old master key must stay.
var ErrIncomplete = errors.New("idv: some secrets could not be re-wrapped")

// Sign returns the signature a developer's backend computes for externalID.
func Sign(secret []byte, externalID string) string {
	m := hmac.New(sha256.New, secret)
	m.Write([]byte(externalID))
	return hex.EncodeToString(m.Sum(nil))
}

// Verify reports whether signature is externalID's signature under any of secrets.
// The comparison is constant-time; a malformed signature simply fails.
func Verify(secrets [][]byte, externalID, signature string) bool {
	got, err := hex.DecodeString(signature)
	if err != nil {
		return false
	}
	ok := false
	for _, s := range secrets {
		m := hmac.New(sha256.New, s)
		m.Write([]byte(externalID))
		ok = hmac.Equal(m.Sum(nil), got) || ok // check every secret: timing does not reveal which matched
	}
	return ok
}

// Service creates, rotates, loads and re-wraps secrets.
type Service struct {
	st   *store.Store
	keys *secrets.KeyRing
}

// New returns a Service.
func New(st *store.Store, keys *secrets.KeyRing) *Service { return &Service{st: st, keys: keys} }

// aad ties a sealed secret to its row and environment, so it cannot be moved.
func aad(env, id uuid.UUID) []byte {
	return []byte("idv_secrets|" + env.String() + "|" + id.String())
}

func newSecret() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return SecretPrefix + new(big.Int).SetBytes(b).Text(62)
}

// Rotate makes a new current secret for env and returns it; this is the only time it is
// shown. Earlier secrets keep working for grace (0 ends them at once), and none outlives
// the newest grace period.
func (s *Service) Rotate(ctx context.Context, env uuid.UUID, grace time.Duration, actor string) (string, error) {
	if grace < 0 || grace > MaxGrace {
		return "", errors.New("idv: the grace period must be between 0 and 720h")
	}
	if actor == "" {
		return "", errors.New("idv: the actor is required for the audit log")
	}
	secret := newSecret()
	id := uuid.Must(uuid.NewV7())
	sealed, err := s.keys.Seal([]byte(secret), aad(env, id))
	if err != nil {
		return "", err
	}
	until := time.Now().Add(grace)
	err = s.st.InEnv(ctx, env, func(q *db.Queries) error {
		if err := q.ExpireCurrentIDVSecret(ctx, db.ExpireCurrentIDVSecretParams{EnvID: env, ExpiresAt: &until}); err != nil {
			return err
		}
		if err := q.ShortenIDVSecrets(ctx, db.ShortenIDVSecretsParams{EnvID: env, ExpiresAt: until}); err != nil {
			return err
		}
		if err := q.DeleteExpiredIDVSecrets(ctx, env); err != nil {
			return err
		}
		if err := q.InsertIDVSecret(ctx, db.InsertIDVSecretParams{
			ID: id, EnvID: env, Sealed: sealed, KeyVersion: int32(s.keys.Current()), //nolint:gosec // versions are small positive integers
		}); err != nil {
			return err
		}
		if err := q.ExpireIDVSecretsBeyond(ctx, db.ExpireIDVSecretsBeyondParams{EnvID: env, Keep: MaxValidSecrets}); err != nil {
			return err
		}
		meta, _ := json.Marshal(map[string]any{"grace_seconds": int64(grace.Seconds())})
		return q.AppendAudit(ctx, db.AppendAuditParams{
			ID: uuid.Must(uuid.NewV7()), ActorType: "system", ActorID: actor, Action: "idv_secret.rotated",
			Target: "environment:" + env.String(), EnvID: &env, Meta: meta,
		})
	})
	if err != nil {
		return "", err
	}
	return secret, nil
}

// Secrets returns env's valid secrets, newest first. A secret that cannot be opened is
// left out rather than failing every login; Rotate replaces it.
func (s *Service) Secrets(ctx context.Context, env uuid.UUID) ([][]byte, error) {
	var rows []db.ListValidIDVSecretsRow
	if err := s.st.InEnv(ctx, env, func(q *db.Queries) error {
		var err error
		rows, err = q.ListValidIDVSecrets(ctx, env)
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
// A secret that cannot be opened is skipped and reported through ErrIncomplete. Each
// update applies only if the row still holds what was read.
func (s *Service) Rewrap(ctx context.Context, actor string) (int, error) {
	var envs []uuid.UUID
	if err := s.st.Admin(ctx, func(q *db.Queries) error {
		var err error
		envs, err = q.ListEnvironmentIDs(ctx)
		return err
	}); err != nil {
		return 0, err
	}
	current := int32(s.keys.Current()) //nolint:gosec // versions are small positive integers
	total, failed := 0, 0
	for _, env := range envs {
		done, bad := 0, 0
		err := s.st.InEnv(ctx, env, func(q *db.Queries) error {
			done, bad = 0, 0
			rows, err := q.ListIDVSecretsNeedingRewrap(ctx, db.ListIDVSecretsNeedingRewrapParams{EnvID: env, CurrentVersion: current})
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
				n, err := q.RewrapIDVSecret(ctx, db.RewrapIDVSecretParams{ID: r.ID, Sealed: sealed, KeyVersion: current, OldSealed: r.Sealed})
				if err != nil {
					return err
				}
				done += int(n)
			}
			if done == 0 {
				return nil
			}
			meta, _ := json.Marshal(map[string]any{"rewrapped_idv_secrets": done, "to_version": current})
			return q.AppendAudit(ctx, db.AppendAuditParams{
				ID: uuid.Must(uuid.NewV7()), ActorType: "system", ActorID: actor,
				Action: "master_key.rotated", Target: "master_key", EnvID: &env, Meta: meta,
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
