package credentials

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/rezify-labs/rezify/internal/secrets"
	"github.com/rezify-labs/rezify/internal/store/db"
	"github.com/rezify-labs/rezify/internal/store/storetest"
)

var (
	oldKey = secrets.GenerateKey()
	newKey = secrets.GenerateKey()
)

func ring(t *testing.T, spec string) *secrets.KeyRing {
	t.Helper()
	r, err := secrets.ParseKeyRing(spec)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

const fcmJSON = `{"type":"service_account","project_id":"demo","private_key":"-----BEGIN PRIVATE KEY-----SECRET"}`

func TestSaveAndLoad(t *testing.T) {
	st := storetest.Get(t)
	s := New(st, ring(t, "1:"+oldKey))
	ctx := context.Background()
	dev, _ := storetest.NewEnvs(t, st)
	if err := s.Save(ctx, dev, "fcm", []byte(fcmJSON), "project demo", "test"); err != nil {
		t.Fatal(err)
	}
	got, err := s.Load(ctx, dev, "fcm")
	if err != nil || string(got) != fcmJSON {
		t.Fatalf("Load = %q, %v", got, err)
	}
}

func TestSaveValidates(t *testing.T) {
	st := storetest.Get(t)
	s := New(st, ring(t, "1:"+oldKey))
	dev, _ := storetest.NewEnvs(t, st)
	ctx := context.Background()
	for name, c := range map[string]struct {
		provider, fp string
		secret       []byte
	}{
		"unknown provider": {"sms", "fp", []byte("x")},
		"empty secret":     {"fcm", "fp", nil},
		"huge secret":      {"fcm", "fp", make([]byte, maxSecret+1)},
		"no fingerprint":   {"fcm", "", []byte("x")},
	} {
		if err := s.Save(ctx, dev, c.provider, c.secret, c.fp, "test"); err == nil {
			t.Errorf("%s: saved", name)
		}
	}
}

// A sealed blob copied into another environment's row must not open there.
func TestBlobCopiedToAnotherEnvironmentDoesNotOpen(t *testing.T) {
	st := storetest.Get(t)
	keys := ring(t, "1:"+oldKey)
	s := New(st, keys)
	ctx := context.Background()
	dev, prod := storetest.NewEnvs(t, st)
	if err := s.Save(ctx, dev, "fcm", []byte(fcmJSON), "fp", "test"); err != nil {
		t.Fatal(err)
	}
	var sealed []byte
	if err := st.InEnv(ctx, dev, func(q *db.Queries) error {
		row, err := q.GetProviderCredential(ctx, db.GetProviderCredentialParams{EnvID: dev, Provider: "fcm"})
		sealed = row.Sealed
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.InEnv(ctx, prod, func(q *db.Queries) error {
		_, err := q.UpsertProviderCredential(ctx, db.UpsertProviderCredentialParams{
			ID: uuid.Must(uuid.NewV7()), EnvID: prod, Provider: "fcm", Sealed: sealed, KeyVersion: 1, Fingerprint: "copied",
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { removeCredential(t, prod, "fcm") })
	if _, err := s.Load(ctx, prod, "fcm"); !errors.Is(err, secrets.ErrDecrypt) {
		t.Fatalf("copied blob: err = %v, want ErrDecrypt", err)
	}
}

func TestRotateMovesEverySecretToTheNewKey(t *testing.T) {
	st := storetest.Get(t)
	ctx := context.Background()
	dev, prod := storetest.NewEnvs(t, st)
	before := New(st, ring(t, "1:"+oldKey))
	for _, env := range []uuid.UUID{dev, prod} {
		for _, p := range []string{"fcm", "apns"} {
			if err := before.Save(ctx, env, p, []byte(p+"-secret-"+env.String()), "fp", "test"); err != nil {
				t.Fatal(err)
			}
		}
	}
	during := New(st, ring(t, "2:"+newKey+",1:"+oldKey))
	// Tests that plant broken rows remove them, so a clean run must report no failures.
	n, err := during.Rotate(ctx, "test")
	if err != nil || n < 4 {
		t.Fatalf("Rotate = %d, %v; want at least this test's 4 secrets and no error", n, err)
	}
	if n, err := during.Rotate(ctx, "test"); err != nil || n != 0 {
		t.Fatalf("second Rotate = %d, %v; want 0", n, err)
	}
	after := New(st, ring(t, "2:"+newKey)) // the old key is retired
	for _, env := range []uuid.UUID{dev, prod} {
		got, err := after.Load(ctx, env, "apns")
		if err != nil || string(got) != "apns-secret-"+env.String() {
			t.Fatalf("Load after rotation = %q, %v", got, err)
		}
	}
}

func TestAuditRecordsSavesWithoutSecrets(t *testing.T) {
	st := storetest.Get(t)
	s := New(st, ring(t, "1:"+oldKey))
	ctx := context.Background()
	dev, _ := storetest.NewEnvs(t, st)
	if err := s.Save(ctx, dev, "fcm", []byte(fcmJSON), "project demo", "member-7"); err != nil {
		t.Fatal(err)
	}
	var entries []db.AuditLog
	if err := st.Admin(ctx, func(q *db.Queries) error {
		var err error
		entries, err = q.ListAuditByTarget(ctx, "credential:"+dev.String()+":fcm")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(entries)
	if len(entries) != 1 || !strings.Contains(string(raw), "credential.saved") || !strings.Contains(string(raw), "member-7") {
		t.Fatalf("audit = %s", raw)
	}
	if strings.Contains(string(raw), "SECRET") || strings.Contains(string(raw), "private_key") {
		t.Fatalf("audit contains the secret: %s", raw)
	}
}

func TestBrokenCredentialDoesNotBlockRotation(t *testing.T) {
	st := storetest.Get(t)
	ctx := context.Background()
	dev, prod := storetest.NewEnvs(t, st)
	before := New(st, ring(t, "1:"+oldKey))
	if err := before.Save(ctx, dev, "fcm", []byte("good"), "fp", "test"); err != nil {
		t.Fatal(err)
	}
	// A blob that will not open: sealed for another environment.
	bad, _ := ring(t, "1:"+oldKey).Seal([]byte("x"), aad(dev, "apns"))
	if err := st.InEnv(ctx, prod, func(q *db.Queries) error {
		_, err := q.UpsertProviderCredential(ctx, db.UpsertProviderCredentialParams{
			ID: uuid.Must(uuid.NewV7()), EnvID: prod, Provider: "apns", Sealed: bad, KeyVersion: 1, Fingerprint: "broken",
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { removeCredential(t, prod, "apns") })
	_, err := New(st, ring(t, "2:"+newKey+",1:"+oldKey)).Rotate(ctx, "test")
	if !errors.Is(err, ErrIncomplete) {
		t.Fatalf("err = %v, want ErrIncomplete", err)
	}
	if strings.Contains(err.Error(), prod.String()) {
		t.Fatalf("error names an environment id: %v", err)
	}
	got, err := New(st, ring(t, "2:"+newKey)).Load(ctx, dev, "fcm")
	if err != nil || string(got) != "good" {
		t.Fatalf("the good credential was not rotated: %q, %v", got, err)
	}
}

// removeCredential deletes a deliberately broken row so it cannot affect other tests.
func removeCredential(t *testing.T, env uuid.UUID, provider string) {
	t.Helper()
	ctx := context.Background()
	if err := storetest.Get(t).InEnv(ctx, env, func(q *db.Queries) error {
		_, err := q.DeleteProviderCredential(ctx, db.DeleteProviderCredentialParams{EnvID: env, Provider: provider})
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// Security review finding: rotation read a blob, an instance still on the old key list
// saved a replacement under the same version, and rotation then wrote the old secret back.
func TestRewrapNeverOverwritesANewerSave(t *testing.T) {
	st := storetest.Get(t)
	ctx := context.Background()
	dev, _ := storetest.NewEnvs(t, st)
	staleInstance := New(st, ring(t, "1:"+oldKey))
	if err := staleInstance.Save(ctx, dev, "fcm", []byte("OLD-COMPROMISED"), "fp1", "test"); err != nil {
		t.Fatal(err)
	}
	var read db.ProviderCredential
	if err := st.InEnv(ctx, dev, func(q *db.Queries) error {
		var err error
		read, err = q.GetProviderCredential(ctx, db.GetProviderCredentialParams{EnvID: dev, Provider: "fcm"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	// Rotation has read and re-wrapped the old blob; meanwhile the stale instance saves.
	rotating := ring(t, "2:"+newKey+",1:"+oldKey)
	rewrapped, _, err := rotating.Rewrap(read.Sealed, aad(dev, "fcm"))
	if err != nil {
		t.Fatal(err)
	}
	if err := staleInstance.Save(ctx, dev, "fcm", []byte("NEW-REPLACEMENT"), "fp2", "test"); err != nil {
		t.Fatal(err)
	}
	var n int64
	if err := st.InEnv(ctx, dev, func(q *db.Queries) error {
		n, err = q.RewrapProviderCredential(ctx, db.RewrapProviderCredentialParams{
			ID: read.ID, Sealed: rewrapped, KeyVersion: 2, OldSealed: read.Sealed,
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatal("rotation overwrote a newer save")
	}
	got, err := New(st, rotating).Load(ctx, dev, "fcm")
	if err != nil || string(got) != "NEW-REPLACEMENT" {
		t.Fatalf("Load = %q, %v; want the replacement", got, err)
	}
}

func TestRotationIsAuditedAsSystem(t *testing.T) {
	st := storetest.Get(t)
	ctx := context.Background()
	dev, _ := storetest.NewEnvs(t, st)
	if err := New(st, ring(t, "1:"+oldKey)).Save(ctx, dev, "webpush", []byte("vapid"), "fp", "test"); err != nil {
		t.Fatal(err)
	}
	if _, err := New(st, ring(t, "2:"+newKey+",1:"+oldKey)).Rotate(ctx, "cli"); err != nil {
		t.Fatal(err)
	}
	var entries []db.AuditLog
	if err := st.Admin(ctx, func(q *db.Queries) error {
		var err error
		entries, err = q.ListAuditByTarget(ctx, "master_key")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.EnvID != nil && *e.EnvID == dev {
			if e.ActorType != "system" || e.ActorID != "cli" {
				t.Fatalf("rotation audited as %s/%s, want system/cli", e.ActorType, e.ActorID)
			}
			return
		}
	}
	t.Fatal("no rotation audit entry for this environment")
}
