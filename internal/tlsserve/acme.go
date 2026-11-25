package tlsserve

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/jackc/pgx/v5"
	"golang.org/x/crypto/acme"
	"golang.org/x/crypto/acme/autocert"

	"github.com/rezify-labs/rezify/internal/secrets"
	"github.com/rezify-labs/rezify/internal/store"
	"github.com/rezify-labs/rezify/internal/store/db"
)

// LetsEncrypt is the default ACME directory.
const LetsEncrypt = "https://acme-v02.api.letsencrypt.org/directory"

// accountKeyName is the cache entry autocert uses for the ACME account key.
const accountKeyName = "acme_account+key"

// ErrIncomplete means Rotate left some cache entries on an older master key.
var ErrIncomplete = errors.New("tls: some cache entries could not be re-wrapped")

// ACMEOptions configures automatic certificates.
type ACMEOptions struct {
	Domains      []string // already validated plain host names
	Email        string
	DirectoryURL string       // empty means Let's Encrypt
	HTTPClient   *http.Client // tests point this at a local CA; nil means the default
	Cache        autocert.Cache
}

// ACMEConfig returns a TLS config whose certificates come from the CA. Every handshake
// for a name that is not configured is refused before autocert runs: autocert's
// TLS-ALPN-01 path would otherwise read the cache for any server name, letting an
// unauthenticated client turn handshakes into database queries. The cache is filtered
// the same way as a second wall. Validation uses TLS-ALPN-01, so Rezify must be reachable
// on port 443 for the domains.
func ACMEConfig(o ACMEOptions) (*tls.Config, error) {
	if len(o.Domains) == 0 {
		return nil, errors.New("tls: acme mode needs at least one domain")
	}
	allowed := map[string]bool{}
	for _, d := range o.Domains {
		allowed[strings.ToLower(d)] = true
	}
	dir := o.DirectoryURL
	if dir == "" {
		dir = LetsEncrypt
	}
	m := &autocert.Manager{
		Prompt:     autocert.AcceptTOS, // the operator accepted via REZIFY_TLS_ACME_ACCEPT_TOS
		HostPolicy: autocert.HostWhitelist(o.Domains...),
		Cache:      domainCache{inner: o.Cache, allowed: allowed},
		Email:      o.Email,
		Client:     &acme.Client{DirectoryURL: dir, HTTPClient: o.HTTPClient},
	}
	cfg := BaseConfig()
	cfg.GetCertificate = func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
		if !allowed[strings.TrimSuffix(strings.ToLower(hello.ServerName), ".")] {
			return nil, errors.New("tls: unknown server name")
		}
		return m.GetCertificate(hello)
	}
	cfg.NextProtos = append(slices.Clone(cfg.NextProtos), acme.ALPNProto)
	return cfg, nil
}

// domainCache passes through only entries that belong to configured names (and the
// account key); anything else is a miss without touching the store.
type domainCache struct {
	inner   autocert.Cache
	allowed map[string]bool
}

func (c domainCache) ok(name string) bool {
	if name == accountKeyName {
		return true
	}
	base, _, _ := strings.Cut(name, "+") // "<domain>", "<domain>+rsa", "<domain>+token"
	return c.allowed[base]
}

func (c domainCache) Get(ctx context.Context, name string) ([]byte, error) {
	if !c.ok(name) {
		return nil, autocert.ErrCacheMiss
	}
	return c.inner.Get(ctx, name)
}

func (c domainCache) Put(ctx context.Context, name string, data []byte) error {
	if !c.ok(name) {
		return errors.New("tls: refusing to cache an entry for an unknown name")
	}
	return c.inner.Put(ctx, name, data)
}

func (c domainCache) Delete(ctx context.Context, name string) error { return c.inner.Delete(ctx, name) }

// DBCache stores ACME state (account key, certificates) in PostgreSQL, sealed with the
// master keys, so every instance shares it and private keys are never stored in clear.
type DBCache struct {
	st    *store.Store
	keys  *secrets.KeyRing
	log   *slog.Logger
	reads atomic.Int64 // database reads, for tests
}

// NewDBCache returns a cache backed by the tls_cache table.
func NewDBCache(st *store.Store, keys *secrets.KeyRing, log *slog.Logger) *DBCache {
	return &DBCache{st: st, keys: keys, log: log}
}

func cacheAAD(name string) []byte { return []byte("tls_cache|" + name) }

// entryKind names a cache entry for logs without the domain.
func entryKind(name string) string {
	switch {
	case name == accountKeyName:
		return "account key"
	case strings.HasSuffix(name, "+token"):
		return "challenge certificate"
	default:
		return "certificate"
	}
}

// Get implements autocert.Cache. An entry that cannot be opened (master key removed or
// replaced, damaged data) is reported as a miss, so autocert obtains a fresh one instead
// of failing every handshake until someone deletes the row by hand.
func (c *DBCache) Get(ctx context.Context, name string) ([]byte, error) {
	c.reads.Add(1)
	var sealed []byte
	err := c.st.Admin(ctx, func(q *db.Queries) error {
		var err error
		sealed, err = q.GetTLSCache(ctx, name)
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, autocert.ErrCacheMiss
	}
	if err != nil {
		return nil, err
	}
	data, err := c.keys.Open(sealed, cacheAAD(name))
	if err != nil {
		c.log.Warn("tls: cached entry cannot be opened with the configured master keys; requesting a new one", "entry", entryKind(name))
		return nil, autocert.ErrCacheMiss
	}
	return data, nil
}

// Put implements autocert.Cache.
func (c *DBCache) Put(ctx context.Context, name string, data []byte) error {
	sealed, err := c.keys.Seal(data, cacheAAD(name))
	if err != nil {
		return err
	}
	return c.st.Admin(ctx, func(q *db.Queries) error {
		return q.PutTLSCache(ctx, db.PutTLSCacheParams{Name: name, Sealed: sealed, KeyVersion: int32(c.keys.Current())}) //nolint:gosec // versions fit 31 bits
	})
}

// Delete implements autocert.Cache.
func (c *DBCache) Delete(ctx context.Context, name string) error {
	return c.st.Admin(ctx, func(q *db.Queries) error { return q.DeleteTLSCache(ctx, name) })
}

// Rotate re-wraps cached entries under the current master key, like provider credentials,
// so the old key can be retired. Entries that cannot be opened are counted and reported
// through ErrIncomplete; the rewrap is audited in the same transaction.
func (c *DBCache) Rotate(ctx context.Context, actor string) (int, error) {
	current := int32(c.keys.Current()) //nolint:gosec // versions fit 31 bits
	total, failed := 0, 0
	err := c.st.Admin(ctx, func(q *db.Queries) error {
		total, failed = 0, 0
		rows, err := q.ListTLSCacheNeedingRewrap(ctx, current)
		if err != nil {
			return err
		}
		for _, r := range rows {
			sealed, changed, err := c.keys.Rewrap(r.Sealed, cacheAAD(r.Name))
			if err != nil {
				failed++
				continue
			}
			if !changed {
				continue
			}
			n, err := q.RewrapTLSCache(ctx, db.RewrapTLSCacheParams{Name: r.Name, Sealed: sealed, KeyVersion: current, OldSealed: r.Sealed})
			if err != nil {
				return err
			}
			total += int(n)
		}
		if total == 0 {
			return nil
		}
		return q.AppendAudit(ctx, db.AppendAuditParams{
			ID: newID(), ActorType: "system", ActorID: actor, Action: "master_key.rotated",
			Target: "tls_cache", Meta: []byte(fmt.Sprintf(`{"rewrapped":%d,"to_version":%d}`, total, current)),
		})
	})
	if err != nil {
		return 0, err
	}
	if failed > 0 {
		return total, fmt.Errorf("%w: %d left on an old master key (they are re-issued when needed)", ErrIncomplete, failed)
	}
	return total, nil
}
