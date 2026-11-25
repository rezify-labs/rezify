package auth

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/rezify-labs/rezify/internal/store/db"
	"github.com/rezify-labs/rezify/internal/store/storetest"
)

func TestNewKeyFormat(t *testing.T) {
	seen := map[string]bool{}
	for _, live := range []bool{true, false} {
		for range 200 {
			key, hash, display := NewKey(live)
			want := testPrefix
			if live {
				want = livePrefix
			}
			if !strings.HasPrefix(key, want) || len(key) != len(want)+secretLen {
				t.Fatalf("key %q has the wrong shape", key)
			}
			if !strings.HasPrefix(key, display) || display == key {
				t.Fatalf("display prefix %q must be a strict prefix of the key", display)
			}
			h, gotLive, err := HashKey(key)
			if err != nil || h != hash || gotLive != live {
				t.Fatalf("HashKey(%q) = %x %v %v", key, h, gotLive, err)
			}
			if seen[key] {
				t.Fatal("duplicate key generated")
			}
			seen[key] = true
		}
	}
}

func TestHashKeyRejectsMalformed(t *testing.T) {
	key, _, _ := NewKey(true)
	for _, bad := range []string{
		"",
		"rzf_live_",
		"sk_live_" + key[len(livePrefix):],
		key + "x",
		key[:len(key)-1],
		key[:len(key)-1] + "!",
		strings.Replace(key, "rzf_live_", "RZF_LIVE_", 1),
	} {
		if _, _, err := HashKey(bad); !errors.Is(err, ErrUnauthenticated) {
			t.Errorf("HashKey(%q) err = %v", bad, err)
		}
	}
}

func TestPrincipalCanUse(t *testing.T) {
	env, other := uuid.New(), uuid.New()
	p := Principal{EnvIDs: []uuid.UUID{env}, Scopes: []string{ScopeSend}}
	if !p.CanUse(env, ScopeSend) {
		t.Fatal("allowed scope denied")
	}
	if p.CanUse(other, ScopeSend) || p.CanUse(env, ScopeSubscribersWrite) {
		t.Fatal("principal used beyond its environments or scopes")
	}
}

func newAuth(t *testing.T) *Authenticator {
	return New(storetest.Get(t))
}

func TestCreateAndAuthenticate(t *testing.T) {
	a := newAuth(t)
	ctx := context.Background()
	_, prod := storetest.NewEnvs(t, a.st)
	svc := storetest.NewService(t, a.st)
	key, created, err := a.CreateKey(ctx, CreateKeyRequest{
		ServiceID: svc, EnvIDs: []uuid.UUID{prod}, Scopes: []string{ScopeSend}, Actor: "test",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(key, livePrefix) || !created.Live {
		t.Fatalf("production key %q should be live", key)
	}
	p, err := a.Authenticate(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	if p.ServiceID != svc || !p.CanUse(prod, ScopeSend) {
		t.Fatalf("principal = %+v", p)
	}
}

func TestKeyCannotMixDevelopmentAndProduction(t *testing.T) {
	a := newAuth(t)
	dev, prod := storetest.NewEnvs(t, a.st)
	svc := storetest.NewService(t, a.st)
	_, _, err := a.CreateKey(context.Background(), CreateKeyRequest{
		ServiceID: svc, EnvIDs: []uuid.UUID{dev, prod}, Scopes: []string{ScopeSend}, Actor: "test",
	})
	if err == nil {
		t.Fatal("one key covering development and production was issued; a test key could reach real users")
	}
}

func TestCreateKeyValidation(t *testing.T) {
	a := newAuth(t)
	dev, _ := storetest.NewEnvs(t, a.st)
	svc := storetest.NewService(t, a.st)
	ctx := context.Background()
	for name, req := range map[string]CreateKeyRequest{
		"unknown scope":       {ServiceID: svc, EnvIDs: []uuid.UUID{dev}, Scopes: []string{"admin:*"}},
		"no scopes":           {ServiceID: svc, EnvIDs: []uuid.UUID{dev}},
		"no environments":     {ServiceID: svc, Scopes: []string{ScopeSend}},
		"unknown environment": {ServiceID: svc, EnvIDs: []uuid.UUID{uuid.New()}, Scopes: []string{ScopeSend}},
		"bad lane":            {ServiceID: svc, EnvIDs: []uuid.UUID{dev}, Scopes: []string{ScopeSend}, Lane: "urgent"},
		"expiry in the past":  {ServiceID: svc, EnvIDs: []uuid.UUID{dev}, Scopes: []string{ScopeSend}, ExpiresAt: ptr(time.Now().Add(-time.Hour))},
	} {
		req.Actor = "test"
		if _, _, err := a.CreateKey(ctx, req); err == nil {
			t.Errorf("%s: key issued", name)
		}
	}
}

func TestRevokedExpiredAndUnknownKeysFailTheSameWay(t *testing.T) {
	a := newAuth(t)
	ctx := context.Background()
	dev, _ := storetest.NewEnvs(t, a.st)
	svc := storetest.NewService(t, a.st)
	issue := func(exp *time.Time) (string, uuid.UUID) {
		key, row, err := a.CreateKey(ctx, CreateKeyRequest{ServiceID: svc, EnvIDs: []uuid.UUID{dev}, Scopes: []string{ScopeSend}, ExpiresAt: exp, Actor: "test"})
		if err != nil {
			t.Fatal(err)
		}
		return key, row.ID
	}
	revoked, revokedID := issue(nil)
	if err := a.RevokeKey(ctx, revokedID, "test"); err != nil {
		t.Fatal(err)
	}
	expiring, _ := issue(ptr(time.Now().Add(time.Hour)))
	a.now = func() time.Time { return time.Now().Add(2 * time.Hour) }
	unknown, _, _ := NewKey(false)
	for name, key := range map[string]string{"revoked": revoked, "expired": expiring, "unknown": unknown, "garbage": "nope"} {
		if _, err := a.Authenticate(ctx, key); err != ErrUnauthenticated { //nolint:errorlint // must be the exact sentinel, nothing more specific
			t.Errorf("%s key: err = %v, want exactly ErrUnauthenticated", name, err)
		}
	}
}

func TestKeyPrefixMustMatchStoredKind(t *testing.T) {
	a := newAuth(t)
	ctx := context.Background()
	dev, _ := storetest.NewEnvs(t, a.st)
	svc := storetest.NewService(t, a.st)
	key, _, err := a.CreateKey(ctx, CreateKeyRequest{ServiceID: svc, EnvIDs: []uuid.UUID{dev}, Scopes: []string{ScopeSend}, Actor: "test"})
	if err != nil {
		t.Fatal(err)
	}
	// Relabelling a test key as live changes its hash, so it is simply unknown.
	relabelled := livePrefix + key[len(testPrefix):]
	if _, err := a.Authenticate(ctx, relabelled); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("relabelled key accepted: %v", err)
	}
}

func TestAuditNeverContainsTheKey(t *testing.T) {
	a := newAuth(t)
	ctx := context.Background()
	dev, _ := storetest.NewEnvs(t, a.st)
	svc := storetest.NewService(t, a.st)
	key, row, err := a.CreateKey(ctx, CreateKeyRequest{ServiceID: svc, EnvIDs: []uuid.UUID{dev}, Scopes: []string{ScopeSend}, Actor: "test"})
	if err != nil {
		t.Fatal(err)
	}
	var entries []db.AuditLog
	if err := a.st.Admin(ctx, func(q *db.Queries) error {
		var err error
		entries, err = q.ListAuditByTarget(ctx, "api_key:"+row.ID.String())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(entries)
	dump := string(raw)
	if !strings.Contains(dump, "api_key.created") {
		t.Fatalf("no audit entry: %s", dump)
	}
	if strings.Contains(dump, key[len(testPrefix):]) {
		t.Fatalf("audit log contains the key secret: %s", dump)
	}
}

func ptr[T any](v T) *T { return &v }

func TestRevokedKeyIsNeverTouched(t *testing.T) {
	a := newAuth(t)
	ctx := context.Background()
	dev, _ := storetest.NewEnvs(t, a.st)
	svc := storetest.NewService(t, a.st)
	key, row, err := a.CreateKey(ctx, CreateKeyRequest{ServiceID: svc, EnvIDs: []uuid.UUID{dev}, Scopes: []string{ScopeSend}, Actor: "test"})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.RevokeKey(ctx, row.ID, "test"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Authenticate(ctx, key); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("revoked key: %v", err)
	}
	var after db.ApiKey
	if err := a.st.Admin(ctx, func(q *db.Queries) error {
		after, err = q.GetAPIKeyByHash(ctx, row.KeyHash)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if after.LastUsedAt != nil {
		t.Fatal("a revoked key refreshed last_used_at")
	}
}

func TestBadKeysAreNotLookedUpRepeatedly(t *testing.T) {
	a := newAuth(t)
	ctx := context.Background()
	unknown, _, _ := NewKey(false)
	for range 50 {
		if _, err := a.Authenticate(ctx, unknown); !errors.Is(err, ErrUnauthenticated) {
			t.Fatal(err)
		}
	}
	if n := a.lookups.Load(); n != 1 {
		t.Fatalf("50 attempts with one unknown key cost %d database reads, want 1", n)
	}
}

func TestMissCacheIsBounded(t *testing.T) {
	m := newMissCache(3, time.Minute)
	now := time.Now()
	for i := range 10 {
		m.add([32]byte{byte(i)}, now)
	}
	if len(m.until) > 3 {
		t.Fatalf("cache holds %d entries, max 3", len(m.until))
	}
	if m.has([32]byte{9}, now.Add(2*time.Minute)) {
		t.Fatal("expired entry still counts")
	}
}
