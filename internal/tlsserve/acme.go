package tlsserve

import (
	"context"
	"crypto/tls"
	"errors"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"
	"golang.org/x/crypto/acme"
	"golang.org/x/crypto/acme/autocert"

	"github.com/rezify-labs/rezify/internal/secrets"
	"github.com/rezify-labs/rezify/internal/store"
	"github.com/rezify-labs/rezify/internal/store/db"
)

// LetsEncrypt is the default ACME directory.
const LetsEncrypt = "https://acme-v02.api.letsencrypt.org/directory"

// ACMEOptions configures automatic certificates.
type ACMEOptions struct {
	Domains      []string
	Email        string
	DirectoryURL string       // empty means Let's Encrypt
	HTTPClient   *http.Client // tests point this at a local CA; nil means the default
	Cache        autocert.Cache
}

// ACMEConfig returns a TLS config whose certificates come from the CA. Certificates are
// requested only for the configured domains, so a client sending made-up server names
// cannot make Rezify spend the CA's rate limits. Validation uses TLS-ALPN-01, so Rezify
// must be reachable on port 443 for the domains.
func ACMEConfig(o ACMEOptions) (*tls.Config, error) {
	if len(o.Domains) == 0 {
		return nil, errors.New("tls: acme mode needs at least one domain")
	}
	dir := o.DirectoryURL
	if dir == "" {
		dir = LetsEncrypt
	}
	m := &autocert.Manager{
		Prompt:     autocert.AcceptTOS, // the operator accepted via REZIFY_TLS_ACME_ACCEPT_TOS
		HostPolicy: autocert.HostWhitelist(o.Domains...),
		Cache:      o.Cache,
		Email:      o.Email,
		Client:     &acme.Client{DirectoryURL: dir, HTTPClient: o.HTTPClient},
	}
	cfg := BaseConfig()
	cfg.GetCertificate = m.GetCertificate
	cfg.NextProtos = append(slices.Clone(cfg.NextProtos), acme.ALPNProto)
	return cfg, nil
}

// DBCache stores ACME state (account key, certificates) in PostgreSQL, sealed with the
// master keys, so every instance shares it and private keys are never stored in clear.
type DBCache struct {
	st   *store.Store
	keys *secrets.KeyRing
}

// NewDBCache returns a cache backed by the tls_cache table.
func NewDBCache(st *store.Store, keys *secrets.KeyRing) *DBCache { return &DBCache{st: st, keys: keys} }

func cacheAAD(name string) []byte { return []byte("tls_cache|" + name) }

// Get implements autocert.Cache.
func (c *DBCache) Get(ctx context.Context, name string) ([]byte, error) {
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
	return c.keys.Open(sealed, cacheAAD(name))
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
// so the old key can be retired. It returns how many entries changed.
func (c *DBCache) Rotate(ctx context.Context) (int, error) {
	current := int32(c.keys.Current()) //nolint:gosec // versions fit 31 bits
	total := 0
	err := c.st.Admin(ctx, func(q *db.Queries) error {
		rows, err := q.ListTLSCacheNeedingRewrap(ctx, current)
		if err != nil {
			return err
		}
		for _, r := range rows {
			sealed, changed, err := c.keys.Rewrap(r.Sealed, cacheAAD(r.Name))
			if err != nil || !changed {
				continue // unreadable entries are simply re-issued by the CA when needed
			}
			n, err := q.RewrapTLSCache(ctx, db.RewrapTLSCacheParams{Name: r.Name, Sealed: sealed, KeyVersion: current, OldSealed: r.Sealed})
			if err != nil {
				return err
			}
			total += int(n)
		}
		return nil
	})
	return total, err
}
