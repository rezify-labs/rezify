// Package credentials stores provider secrets (FCM service accounts, APNs keys, VAPID
// keys...) sealed with envelope encryption. Plaintext exists only in memory, for the
// length of a Load call; the API never returns it after a save.
package credentials

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/rezify-labs/rezify/internal/provider/apns"
	"github.com/rezify-labs/rezify/internal/provider/fcm"
	"github.com/rezify-labs/rezify/internal/provider/hms"
	"github.com/rezify-labs/rezify/internal/provider/honor"
	"github.com/rezify-labs/rezify/internal/provider/oppo"
	"github.com/rezify-labs/rezify/internal/provider/vivo"
	"github.com/rezify-labs/rezify/internal/provider/webpush"
	"github.com/rezify-labs/rezify/internal/provider/xiaomi"
	"github.com/rezify-labs/rezify/internal/secrets"
	"github.com/rezify-labs/rezify/internal/store"
	"github.com/rezify-labs/rezify/internal/store/db"
)

// maxSecret bounds an uploaded credential; real ones are a few kilobytes.
const maxSecret = 64 << 10

var providers = []string{"fcm", "apns", "webpush", "hms", "xiaomi", "oppo", "vivo", "honor", "unifiedpush"}

// ErrNotFound means the environment has no credential for the provider.
var ErrNotFound = errors.New("credentials: no credential for this provider")

// ErrIncomplete means Rotate moved every credential it could but some would not open
// (tampered, or sealed under a key that is no longer configured). They keep their old
// version, so the old master key must not be retired yet.
var ErrIncomplete = errors.New("credentials: some credentials could not be re-wrapped")

// Service seals, stores, loads and rotates provider credentials.
type Service struct {
	st   *store.Store
	keys *secrets.KeyRing
}

// New returns a Service.
func New(st *store.Store, keys *secrets.KeyRing) *Service { return &Service{st: st, keys: keys} }

// aad ties a sealed blob to its environment and provider, so it cannot be moved.
func aad(env uuid.UUID, provider string) []byte {
	return []byte("provider_credentials|" + env.String() + "|" + provider)
}

// Save seals secret and stores it, replacing any previous credential for the provider.
// The fingerprint (for example "project demo" or "key ABC123 team XYZ") is what the
// dashboard shows instead of the secret.
func (s *Service) Save(ctx context.Context, env uuid.UUID, provider string, secret []byte, fingerprint, actor string) error {
	switch {
	case !slices.Contains(providers, provider):
		return fmt.Errorf("credentials: unknown provider %q", provider)
	case len(secret) == 0 || len(secret) > maxSecret:
		return fmt.Errorf("credentials: a secret must be 1 to %d bytes", maxSecret)
	case fingerprint == "" || len(fingerprint) > 200:
		return errors.New("credentials: a fingerprint of 1 to 200 characters is required")
	case actor == "":
		return errors.New("credentials: the acting member is required for the audit log")
	}
	sealed, err := s.keys.Seal(secret, aad(env, provider))
	if err != nil {
		return err
	}
	return s.st.InEnv(ctx, env, func(q *db.Queries) error {
		if _, err := q.UpsertProviderCredential(ctx, db.UpsertProviderCredentialParams{
			ID: uuid.Must(uuid.NewV7()), EnvID: env, Provider: provider, Sealed: sealed,
			KeyVersion: int32(s.keys.Current()), Fingerprint: fingerprint, //nolint:gosec // versions are small positive integers
		}); err != nil {
			return err
		}
		meta, _ := json.Marshal(map[string]any{"fingerprint": fingerprint, "key_version": s.keys.Current()})
		return q.AppendAudit(ctx, db.AppendAuditParams{
			ID: uuid.Must(uuid.NewV7()), ActorType: "member", ActorID: actor, Action: "credential.saved",
			Target: "credential:" + env.String() + ":" + provider, EnvID: &env, Meta: meta,
		})
	})
}

// Load returns the plaintext secret. Callers must not log or persist it.
func (s *Service) Load(ctx context.Context, env uuid.UUID, provider string) ([]byte, error) {
	var row db.ProviderCredential
	err := s.st.InEnv(ctx, env, func(q *db.Queries) error {
		var err error
		row, err = q.GetProviderCredential(ctx, db.GetProviderCredentialParams{EnvID: env, Provider: provider})
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return s.keys.Open(row.Sealed, aad(env, provider))
}

// Rotate re-wraps every credential that is not on the current master key and returns how
// many changed. One bad credential never blocks the others: it is skipped, counted, and
// reported through ErrIncomplete. It is safe to re-run and to run while Rezify serves
// traffic: each update only applies if the row still has the version it read.
func (s *Service) Rotate(ctx context.Context, actor string) (int, error) {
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
		after := uuid.Nil
		for {
			var page []db.ListCredentialsNeedingRewrapRow
			pageDone, pageFailed := 0, 0 // counted only once the page's transaction commits
			err := s.st.InEnv(ctx, env, func(q *db.Queries) error {
				pageDone, pageFailed = 0, 0
				var err error
				page, err = q.ListCredentialsNeedingRewrap(ctx, db.ListCredentialsNeedingRewrapParams{
					EnvID: env, CurrentVersion: current, AfterID: after, Limit: 100,
				})
				if err != nil {
					return err
				}
				for _, c := range page {
					sealed, changed, err := s.keys.Rewrap(c.Sealed, aad(env, c.Provider))
					if err != nil {
						pageFailed++
						continue
					}
					if !changed {
						continue
					}
					n, err := q.RewrapProviderCredential(ctx, db.RewrapProviderCredentialParams{
						ID: c.ID, Sealed: sealed, KeyVersion: current, OldSealed: c.Sealed,
					})
					if err != nil {
						return err
					}
					pageDone += int(n)
				}
				if pageDone == 0 {
					return nil
				}
				// Audited in the same transaction as the change it records.
				meta, _ := json.Marshal(map[string]any{"rewrapped": pageDone, "to_version": current})
				return q.AppendAudit(ctx, db.AppendAuditParams{
					ID: uuid.Must(uuid.NewV7()), ActorType: "system", ActorID: actor,
					Action: "master_key.rotated", Target: "master_key", EnvID: &env, Meta: meta,
				})
			})
			if err != nil {
				return total, err
			}
			total += pageDone
			failed += pageFailed
			if len(page) < 100 {
				break
			}
			after = page[len(page)-1].ID
		}
	}
	if failed > 0 {
		return total, fmt.Errorf("%w: %d left on their old master key version", ErrIncomplete, failed)
	}
	return total, nil
}

// credentialParsers check an uploaded credential and name it for people, without
// revealing it.
var parsers = map[string]func([]byte) (string, error){
	"fcm": func(b []byte) (string, error) {
		c, _, err := fcm.Parse(b)
		return fcm.Fingerprint(c), err
	},
	"apns": func(b []byte) (string, error) {
		c, _, err := apns.Parse(b)
		return apns.Fingerprint(c), err
	},
	"webpush": func(b []byte) (string, error) {
		c, _, err := webpush.ParseCredential(b)
		return webpush.Fingerprint(c), err
	},
	"hms": func(b []byte) (string, error) {
		c, err := hms.Parse(b)
		return hms.Fingerprint(c), err
	},
	"xiaomi": func(b []byte) (string, error) {
		c, err := xiaomi.Parse(b)
		return xiaomi.Fingerprint(c), err
	},
	"oppo": func(b []byte) (string, error) {
		c, err := oppo.Parse(b)
		return oppo.Fingerprint(c), err
	},
	"vivo": func(b []byte) (string, error) {
		c, err := vivo.Parse(b)
		return vivo.Fingerprint(c), err
	},
	"honor": func(b []byte) (string, error) {
		c, err := honor.Parse(b)
		return honor.Fingerprint(c), err
	},
	"unifiedpush": func(b []byte) (string, error) { // a VAPID key, as for Web Push
		c, _, err := webpush.ParseCredential(b)
		return webpush.Fingerprint(c), err
	},
}


// Parser returns the check for a provider's uploaded credential: it validates the file
// and names it for people (the fingerprint) without revealing it.
func Parser(provider string) (func([]byte) (string, error), bool) {
	p, ok := parsers[provider]
	return p, ok
}

// Providers lists the providers a credential can be stored for.
func Providers() []string { return slices.Clone(providers) }
