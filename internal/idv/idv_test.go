package idv

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/rezify-labs/rezify/internal/secrets"
	"github.com/rezify-labs/rezify/internal/store/db"
	"github.com/rezify-labs/rezify/internal/store/storetest"
)

var oldKey, newKey = secrets.GenerateKey(), secrets.GenerateKey()

func ring(t *testing.T, spec string) *secrets.KeyRing {
	t.Helper()
	r, err := secrets.ParseKeyRing(spec)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// The documented recipe, written independently of Sign, so a backend following the docs
// produces what Rezify checks.
func recipe(secret, externalID string) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(externalID))
	return hex.EncodeToString(m.Sum(nil))
}

func TestSignAndVerify(t *testing.T) {
	a, b := []byte("rzf_idv_a"), []byte("rzf_idv_b")
	sig := Sign(a, "user-42")
	if sig != recipe("rzf_idv_a", "user-42") {
		t.Fatal("Sign does not follow the documented recipe")
	}
	if !Verify([][]byte{b, a}, "user-42", sig) {
		t.Fatal("valid signature under the second secret rejected")
	}
	if !Verify([][]byte{a}, "user-42", strings.ToUpper(sig)) {
		t.Fatal("upper-case hex rejected")
	}
	for name, c := range map[string]struct {
		secrets [][]byte
		id, sig string
	}{
		"another user's signature": {[][]byte{a}, "user-43", sig},
		"another secret":           {[][]byte{b}, "user-42", sig},
		"no secrets":               {nil, "user-42", sig},
		"truncated":                {[][]byte{a}, "user-42", sig[:62]},
		"not hex":                  {[][]byte{a}, "user-42", strings.Repeat("z", 64)},
		"empty":                    {[][]byte{a}, "user-42", ""},
	} {
		if Verify(c.secrets, c.id, c.sig) {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestRotateWithGrace(t *testing.T) {
	st := storetest.Get(t)
	ctx := context.Background()
	dev, prod := storetest.NewEnvs(t, st)
	s := New(st, ring(t, "1:"+oldKey))

	if got, err := s.Secrets(ctx, dev); err != nil || len(got) != 0 {
		t.Fatalf("before any rotation: %d secrets, %v", len(got), err)
	}
	first, err := s.Rotate(ctx, dev, time.Hour, "test")
	if err != nil || !strings.HasPrefix(first, SecretPrefix) || len(first) < len(SecretPrefix)+40 {
		t.Fatalf("Rotate = %q, %v", first, err)
	}
	second, err := s.Rotate(ctx, dev, time.Hour, "test")
	if err != nil || second == first {
		t.Fatalf("second Rotate = %q, %v", second, err)
	}
	got, err := s.Secrets(ctx, dev)
	if err != nil || len(got) != 2 || string(got[0]) != second || string(got[1]) != first {
		t.Fatalf("during the grace period: %d secrets, %v; want the new one then the old one", len(got), err)
	}
	if other, _ := s.Secrets(ctx, prod); len(other) != 0 {
		t.Fatal("another environment sees these secrets")
	}

	// A rotation without grace ends every earlier secret at once.
	third, err := s.Rotate(ctx, dev, 0, "test")
	if err != nil {
		t.Fatal(err)
	}
	got, _ = s.Secrets(ctx, dev)
	if len(got) != 1 || string(got[0]) != third {
		t.Fatalf("after a rotation without grace: %d secrets, want only the newest", len(got))
	}

	for _, g := range []time.Duration{-time.Second, MaxGrace + time.Second} {
		if _, err := s.Rotate(ctx, dev, g, "test"); err == nil {
			t.Errorf("grace %v accepted", g)
		}
	}
	if _, err := s.Rotate(ctx, dev, 0, ""); err == nil {
		t.Error("rotation without an actor accepted")
	}
}

// A longer grace on a later rotation never extends an earlier secret beyond the newest
// deadline, so repeated rotations cannot keep an old secret alive.
func TestGraceNeverExtendsAnOlderSecret(t *testing.T) {
	st := storetest.Get(t)
	ctx := context.Background()
	dev, _ := storetest.NewEnvs(t, st)
	s := New(st, ring(t, "1:"+oldKey))
	a, _ := s.Rotate(ctx, dev, 720*time.Hour, "test")
	b, _ := s.Rotate(ctx, dev, time.Hour, "test") // a: now+1h
	c, _ := s.Rotate(ctx, dev, 0, "test")         // a and b: now
	got, _ := s.Secrets(ctx, dev)
	if len(got) != 1 || string(got[0]) != c {
		t.Fatalf("got %d secrets; a=%v b=%v still valid", len(got), contains(got, a), contains(got, b))
	}
}

func TestAtMostFiveSecretsStayValid(t *testing.T) {
	st := storetest.Get(t)
	ctx := context.Background()
	dev, _ := storetest.NewEnvs(t, st)
	s := New(st, ring(t, "1:"+oldKey))
	var made []string
	for range MaxValidSecrets + 2 {
		x, err := s.Rotate(ctx, dev, time.Hour, "test")
		if err != nil {
			t.Fatal(err)
		}
		made = append(made, x)
	}
	got, _ := s.Secrets(ctx, dev)
	if len(got) != MaxValidSecrets || contains(got, made[0]) || contains(got, made[1]) || !contains(got, made[len(made)-1]) {
		t.Fatalf("got %d secrets; want the newest %d, the two oldest ended", len(got), MaxValidSecrets)
	}
	var n int
	_ = st.InEnv(ctx, dev, func(q *db.Queries) error {
		rows, err := q.ListIDVSecretsNeedingRewrap(ctx, db.ListIDVSecretsNeedingRewrapParams{EnvID: dev, CurrentVersion: 0})
		n = len(rows)
		return err
	})
	if n > MaxValidSecrets+2 {
		t.Fatalf("%d rows stored", n)
	}
}

func contains(list [][]byte, s string) bool {
	for _, x := range list {
		if string(x) == s {
			return true
		}
	}
	return false
}

// A sealed secret is bound to its row: copied to another environment it does not open.
func TestSealedSecretIsBoundToItsEnvironment(t *testing.T) {
	st := storetest.Get(t)
	ctx := context.Background()
	dev, prod := storetest.NewEnvs(t, st)
	s := New(st, ring(t, "1:"+oldKey))
	if _, err := s.Rotate(ctx, dev, 0, "test"); err != nil {
		t.Fatal(err)
	}
	var row db.ListValidIDVSecretsRow
	if err := st.InEnv(ctx, dev, func(q *db.Queries) error {
		rows, err := q.ListValidIDVSecrets(ctx, dev)
		row = rows[0]
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.InEnv(ctx, prod, func(q *db.Queries) error {
		return q.InsertIDVSecret(ctx, db.InsertIDVSecretParams{ID: uuid.Must(uuid.NewV7()), EnvID: prod, Sealed: row.Sealed, KeyVersion: 1})
	}); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Secrets(ctx, prod); err != nil || len(got) != 0 {
		t.Fatalf("copied secret opened in another environment: %d, %v", len(got), err)
	}
	if err := st.InEnv(ctx, prod, func(q *db.Queries) error { return q.DeleteExpiredIDVSecrets(ctx, prod) }); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { // leave no undecryptable row for the rewrap test
		_ = st.InEnv(ctx, prod, func(q *db.Queries) error {
			return q.ExpireCurrentIDVSecret(ctx, db.ExpireCurrentIDVSecretParams{EnvID: prod, ExpiresAt: new(time.Now().Add(-time.Hour))})
		})
		_ = st.InEnv(ctx, prod, func(q *db.Queries) error { return q.DeleteExpiredIDVSecrets(ctx, prod) })
	})
}

func TestRewrapMovesSecretsToTheNewKey(t *testing.T) {
	st := storetest.Get(t)
	ctx := context.Background()
	dev, _ := storetest.NewEnvs(t, st)
	secret, err := New(st, ring(t, "1:"+oldKey)).Rotate(ctx, dev, 0, "test")
	if err != nil {
		t.Fatal(err)
	}
	during := New(st, ring(t, "2:"+newKey+",1:"+oldKey))
	if n, err := during.Rewrap(ctx, "test"); err != nil || n < 1 {
		t.Fatalf("Rewrap = %d, %v", n, err)
	}
	if n, err := during.Rewrap(ctx, "test"); err != nil || n != 0 {
		t.Fatalf("second Rewrap = %d, %v; want 0", n, err)
	}
	got, err := New(st, ring(t, "2:"+newKey)).Secrets(ctx, dev) // the old key is retired
	if err != nil || len(got) != 1 || string(got[0]) != secret {
		t.Fatalf("after rewrap: %d secrets, %v", len(got), err)
	}
}
