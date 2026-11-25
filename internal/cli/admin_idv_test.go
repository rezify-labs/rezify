package cli

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/rezify-labs/rezify/internal/idv"
	"github.com/rezify-labs/rezify/internal/secrets"
	"github.com/rezify-labs/rezify/internal/store/db"
	"github.com/rezify-labs/rezify/internal/store/storetest"
)

func TestAdminIdentityVerification(t *testing.T) {
	st := storetest.Get(t)
	key := secrets.GenerateKey()
	t.Setenv("REZIFY_QUEUE_DRIVER", "memory")
	t.Setenv("REZIFY_DATABASE_URL", storetest.URL(t))
	t.Setenv("REZIFY_MASTER_KEYS", "1:"+key)
	dev, prod := storetest.NewEnvs(t, st)
	ctx := context.Background()
	run := func(args ...string) (string, error) {
		var out bytes.Buffer
		err := Run(ctx, append([]string{"admin"}, args...), &out, &out)
		return out.String(), err
	}

	out, err := run("idv-secret", prod.String())
	if err != nil {
		t.Fatal(err)
	}
	secret := strings.SplitN(out, "\n", 2)[0]
	if !strings.HasPrefix(secret, idv.SecretPrefix) {
		t.Fatalf("output does not start with the secret: %q", out)
	}
	ring, _ := secrets.ParseKeyRing("1:" + key)
	got, err := idv.New(st, ring).Secrets(ctx, prod)
	if err != nil || len(got) != 1 || string(got[0]) != secret {
		t.Fatalf("stored secrets = %d, %v; want the one shown", len(got), err)
	}

	if _, err := run("idv-required", prod.String(), "false"); err == nil || !strings.Contains(err.Error(), "production") {
		t.Fatalf("relaxing production: %v", err)
	}
	if _, err := run("idv-required", dev.String(), "false"); err != nil {
		t.Fatal(err)
	}
	var e db.Environment
	_ = st.Admin(ctx, func(q *db.Queries) error { e, err = q.GetEnvironment(ctx, dev); return err })
	if e.IdvRequired {
		t.Fatal("development environment still requires verification")
	}

	for _, args := range [][]string{
		{"idv-secret", "not-a-uuid"},
		{"idv-secret", dev.String(), "721h"},
		{"idv-secret", dev.String(), "-1h"},
		{"idv-secret", "00000000-0000-7000-8000-000000000000"},
		{"idv-required", dev.String(), "maybe"},
		{"idv-required", "00000000-0000-7000-8000-000000000000", "false"},
	} {
		if _, err := run(args...); err == nil {
			t.Errorf("%v accepted", args)
		}
	}

	t.Setenv("REZIFY_MASTER_KEYS", "")
	if _, err := run("idv-secret", dev.String()); err == nil || !strings.Contains(err.Error(), "REZIFY_MASTER_KEYS") {
		t.Fatalf("without master keys: %v", err)
	}
}
