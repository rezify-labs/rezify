package webhooks

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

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

var anyEvents = []string{EventDeliverySent}

// The documented recipe, written independently of Sign: hex(HMAC-SHA256(secret, t + "." + body)).
func recipe(secret string, ts int64, body string) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(strconv.FormatInt(ts, 10) + "." + body))
	return hex.EncodeToString(m.Sum(nil))
}

func TestSignAndVerify(t *testing.T) {
	a, b := "rzf_whsec_a", "rzf_whsec_b"
	at := time.Unix(1_800_000_000, 0)
	body := []byte(`{"id":"evt_1"}`)
	h := Sign([][]byte{[]byte(a), []byte(b)}, at, body)
	if want := "t=1800000000,v1=" + recipe(a, 1_800_000_000, string(body)) + ",v1=" + recipe(b, 1_800_000_000, string(body)); h != want {
		t.Fatalf("header %q\nwant   %q", h, want)
	}
	for _, s := range []string{a, b} {
		if err := Verify([]byte(s), h, body, at.Add(time.Minute)); err != nil {
			t.Errorf("verify with %s: %v", s, err)
		}
	}
	for name, err := range map[string]error{
		"tampered body":    Verify([]byte(a), h, []byte(`{"id":"evt_2"}`), at),
		"wrong secret":     Verify([]byte("rzf_whsec_c"), h, body, at),
		"too old":          Verify([]byte(a), h, body, at.Add(6*time.Minute)),
		"from the future":  Verify([]byte(a), h, body, at.Add(-6*time.Minute)),
		"malformed header": Verify([]byte(a), "v1=abc", body, at),
	} {
		if err == nil {
			t.Errorf("%s verified", name)
		}
	}
}

func TestCreateShowsTheSecretOnceAndLimitsEndpoints(t *testing.T) {
	st := storetest.Get(t)
	ctx := context.Background()
	dev, _ := storetest.NewEnvs(t, st)
	s := New(st, ring(t, "1:"+oldKey))
	ep, secret, err := s.Create(ctx, dev, "https://hooks.example.com/a", anyEvents, "orders", "test")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(secret, SecretPrefix) || len(secret) < len(SecretPrefix)+40 {
		t.Fatalf("secret %q", secret)
	}
	got, err := s.Secrets(ctx, dev, ep.ID)
	if err != nil || len(got) != 1 || string(got[0]) != secret {
		t.Fatalf("Secrets = %d, %v", len(got), err)
	}
	for i := 1; i < MaxEndpoints; i++ {
		if _, _, err := s.Create(ctx, dev, "https://hooks.example.com/"+strconv.Itoa(i), anyEvents, "", "test"); err != nil {
			t.Fatalf("endpoint %d: %v", i+1, err)
		}
	}
	if _, _, err := s.Create(ctx, dev, "https://hooks.example.com/x", anyEvents, "", "test"); !errors.Is(err, ErrTooMany) {
		t.Fatalf("endpoint %d: err = %v; want ErrTooMany", MaxEndpoints+1, err)
	}
	for _, bad := range [][]string{nil, {"delivery.opened"}, {"delivery.sent", "delivery.sent"}} {
		if _, _, err := s.Create(ctx, dev, "https://hooks.example.com/y", bad, "", "test"); err == nil {
			t.Errorf("events %v accepted", bad)
		}
	}
}

// A rotation keeps the previous secret signing for the overlap; 0 ends it at once; a
// second rotation inside an overlap ends the oldest, so two are valid at most.
func TestRotateWithOverlap(t *testing.T) {
	st := storetest.Get(t)
	ctx := context.Background()
	dev, _ := storetest.NewEnvs(t, st)
	s := New(st, ring(t, "1:"+oldKey))
	ep, first, err := s.Create(ctx, dev, "https://hooks.example.com/a", anyEvents, "", "test")
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.Rotate(ctx, dev, ep.ID, time.Hour, "test")
	if err != nil || second == first {
		t.Fatalf("rotate: %v", err)
	}
	got, _ := s.Secrets(ctx, dev, ep.ID)
	if len(got) != 2 || string(got[0]) != second || string(got[1]) != first {
		t.Fatalf("during the overlap: %d secrets; want the new one, then the old", len(got))
	}
	third, err := s.Rotate(ctx, dev, ep.ID, time.Hour, "test")
	if err != nil {
		t.Fatal(err)
	}
	got, _ = s.Secrets(ctx, dev, ep.ID)
	if len(got) != 2 || string(got[0]) != third || string(got[1]) != second {
		t.Fatalf("after a second rotation: %d secrets; want third then second", len(got))
	}
	fourth, err := s.Rotate(ctx, dev, ep.ID, 0, "test")
	if err != nil {
		t.Fatal(err)
	}
	if got, _ = s.Secrets(ctx, dev, ep.ID); len(got) != 1 || string(got[0]) != fourth {
		t.Fatalf("overlap 0: %d secrets; want only the new one", len(got))
	}
	for _, bad := range []time.Duration{-time.Second, MaxOverlap + time.Second} {
		if _, err := s.Rotate(ctx, dev, ep.ID, bad, "test"); err == nil {
			t.Errorf("overlap %v accepted", bad)
		}
	}
	if _, err := s.Rotate(ctx, dev, uuid.New(), time.Hour, "test"); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown endpoint: %v", err)
	}
}

// A sealed secret moved to another endpoint's row does not open there.
func TestSealedSecretIsBoundToItsRow(t *testing.T) {
	st := storetest.Get(t)
	ctx := context.Background()
	dev, _ := storetest.NewEnvs(t, st)
	s := New(st, ring(t, "1:"+oldKey))
	a, _, err := s.Create(ctx, dev, "https://hooks.example.com/a", anyEvents, "", "test")
	if err != nil {
		t.Fatal(err)
	}
	b, _, err := s.Create(ctx, dev, "https://hooks.example.com/b", anyEvents, "", "test")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.InEnv(ctx, dev, func(q *db.Queries) error {
		as, err := q.ListValidWebhookSecrets(ctx, db.ListValidWebhookSecretsParams{EnvID: dev, EndpointID: a.ID})
		if err != nil {
			return err
		}
		return q.InsertWebhookSecret(ctx, db.InsertWebhookSecretParams{ID: uuid.Must(uuid.NewV7()), EnvID: dev, EndpointID: b.ID, Sealed: as[0].Sealed, KeyVersion: 1})
	}); err != nil {
		t.Fatal(err)
	}
	got, err := s.Secrets(ctx, dev, b.ID)
	if err != nil || len(got) != 1 {
		t.Fatalf("b's secrets: %d, %v; want its own only, the moved copy left out", len(got), err)
	}
	// The database is shared: remove the copy, which no Rewrap can open either.
	if err := st.InEnv(ctx, dev, func(q *db.Queries) error {
		_, err := q.DeleteWebhookEndpoint(ctx, db.DeleteWebhookEndpointParams{EnvID: dev, ID: b.ID})
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestRewrapMovesSecretsToTheNewKey(t *testing.T) {
	st := storetest.Get(t)
	ctx := context.Background()
	dev, _ := storetest.NewEnvs(t, st)
	ep, secret, err := New(st, ring(t, "1:"+oldKey)).Create(ctx, dev, "https://hooks.example.com/a", anyEvents, "", "test")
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
	got, err := New(st, ring(t, "2:"+newKey)).Secrets(ctx, dev, ep.ID)
	if err != nil || len(got) != 1 || string(got[0]) != secret {
		t.Fatalf("after rewrap: %d secrets, %v", len(got), err)
	}
}

// Concurrent rotations are serialised per endpoint: two secrets stay valid at most, and
// exactly one has no expiry.
func TestConcurrentRotationsKeepTwo(t *testing.T) {
	st := storetest.Get(t)
	ctx := context.Background()
	dev, _ := storetest.NewEnvs(t, st)
	s := New(st, ring(t, "1:"+oldKey))
	ep, _, err := s.Create(ctx, dev, "https://hooks.example.com/r", anyEvents, "", "test")
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := s.Rotate(ctx, dev, ep.ID, time.Hour, "test"); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	var valid, current int64
	sqlCount(t, dev, `SELECT count(*) FROM webhook_secrets WHERE endpoint_id = $1 AND (expires_at IS NULL OR expires_at > now())`, ep.ID, &valid)
	sqlCount(t, dev, `SELECT count(*) FROM webhook_secrets WHERE endpoint_id = $1 AND expires_at IS NULL`, ep.ID, &current)
	if valid != 2 || current != 1 {
		t.Fatalf("%d valid secrets, %d without expiry; want 2 and 1", valid, current)
	}
}

func sqlCount(t *testing.T, env uuid.UUID, query string, arg any, n *int64) {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, storetest.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx) //nolint:errcheck // test cleanup
	if err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT set_config('rezify.env_id', $1, true)", env.String()); err != nil {
			return err
		}
		return tx.QueryRow(ctx, query, arg).Scan(n)
	}); err != nil {
		t.Fatal(err)
	}
}
