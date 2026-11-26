package cli

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/rezify-labs/rezify/internal/credentials"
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

func TestAdminSetCredential(t *testing.T) {
	st := storetest.Get(t)
	key := secrets.GenerateKey()
	t.Setenv("REZIFY_QUEUE_DRIVER", "memory")
	t.Setenv("REZIFY_DATABASE_URL", storetest.URL(t))
	t.Setenv("REZIFY_MASTER_KEYS", "1:"+key)
	dev, _ := storetest.NewEnvs(t, st)
	ctx := context.Background()
	rsaKey, _ := rsa.GenerateKey(rand.Reader, 2048)
	der, _ := x509.MarshalPKCS8PrivateKey(rsaKey)
	sa, _ := json.Marshal(map[string]string{
		"type": "service_account", "project_id": "demo-project", "private_key_id": "k",
		"private_key":  string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})),
		"client_email": "s@demo-project.iam.gserviceaccount.com",
	})
	dir := t.TempDir()
	good, bad := filepath.Join(dir, "sa.json"), filepath.Join(dir, "bad.json")
	_ = os.WriteFile(good, sa, 0o600)
	_ = os.WriteFile(bad, []byte(`{"type":"authorized_user"}`), 0o600)
	var out bytes.Buffer
	if err := Run(ctx, []string{"admin", "set-credential", dev.String(), "fcm", good}, &out, &out); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "PRIVATE KEY") || !strings.Contains(out.String(), "project demo-project") {
		t.Fatalf("output: %q", out.String())
	}
	ring, _ := secrets.ParseKeyRing("1:" + key)
	if got, err := credentials.New(st, ring).Load(ctx, dev, "fcm"); err != nil || !bytes.Equal(got, sa) {
		t.Fatalf("stored credential differs: %v", err)
	}
	for _, args := range [][]string{
		{"set-credential", dev.String(), "fcm", bad},
		{"set-credential", dev.String(), "apns", good}, // an FCM file is not an APNs key
		{"set-credential", dev.String(), "webpush", good},
		{"set-credential", dev.String(), "fcm", filepath.Join(dir, "missing.json")},
		{"set-credential", "not-a-uuid", "fcm", good},
	} {
		if err := Run(ctx, append([]string{"admin"}, args...), io.Discard, io.Discard); err == nil {
			t.Errorf("%v accepted", args)
		}
	}
}

func TestAdminSetAPNsCredential(t *testing.T) {
	st := storetest.Get(t)
	key := secrets.GenerateKey()
	t.Setenv("REZIFY_QUEUE_DRIVER", "memory")
	t.Setenv("REZIFY_DATABASE_URL", storetest.URL(t))
	t.Setenv("REZIFY_MASTER_KEYS", "1:"+key)
	dev, _ := storetest.NewEnvs(t, st)
	ec, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	der, _ := x509.MarshalPKCS8PrivateKey(ec)
	file := filepath.Join(t.TempDir(), "apns.json")
	b, _ := json.Marshal(map[string]any{"key_id": "ABC123DEFG", "team_id": "TEAM123456", "bundle_id": "com.example.app",
		"private_key": string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})), "sandbox": true})
	_ = os.WriteFile(file, b, 0o600)
	var out bytes.Buffer
	if err := Run(context.Background(), []string{"admin", "set-credential", dev.String(), "apns", file}, &out, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "key ABC123DEFG, team TEAM123456, com.example.app (sandbox)") || strings.Contains(out.String(), "PRIVATE KEY") {
		t.Fatalf("output: %q", out.String())
	}
}

func TestAdminSetHMSCredential(t *testing.T) {
	st := storetest.Get(t)
	key := secrets.GenerateKey()
	t.Setenv("REZIFY_QUEUE_DRIVER", "memory")
	t.Setenv("REZIFY_DATABASE_URL", storetest.URL(t))
	t.Setenv("REZIFY_MASTER_KEYS", "1:"+key)
	dev, _ := storetest.NewEnvs(t, st)
	dir := t.TempDir()
	file, bad := filepath.Join(dir, "hms.json"), filepath.Join(dir, "bad.json")
	raw := []byte(`{"app_id":"10001","client_id":"20002","client_secret":"hms-client-secret-value"}`)
	_ = os.WriteFile(file, raw, 0o600)
	_ = os.WriteFile(bad, []byte(`{"client_id":"x"}`), 0o600)
	var out bytes.Buffer
	if err := Run(context.Background(), []string{"admin", "set-credential", dev.String(), "hms", file}, &out, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "app 10001, client 20002") || strings.Contains(out.String(), "hms-client-secret-value") {
		t.Fatalf("output: %q", out.String())
	}
	ring, _ := secrets.ParseKeyRing("1:" + key)
	if got, err := credentials.New(st, ring).Load(context.Background(), dev, "hms"); err != nil || !bytes.Equal(got, raw) {
		t.Fatalf("stored credential differs: %v", err)
	}
	if err := Run(context.Background(), []string{"admin", "set-credential", dev.String(), "hms", bad}, io.Discard, io.Discard); err == nil {
		t.Fatal("a bad HMS credential was accepted")
	}
}

func TestAdminSetOEMCredentials(t *testing.T) {
	st := storetest.Get(t)
	key := secrets.GenerateKey()
	t.Setenv("REZIFY_QUEUE_DRIVER", "memory")
	t.Setenv("REZIFY_DATABASE_URL", storetest.URL(t))
	t.Setenv("REZIFY_MASTER_KEYS", "1:"+key)
	dev, _ := storetest.NewEnvs(t, st)
	ring, _ := secrets.ParseKeyRing("1:" + key)
	dir := t.TempDir()
	for name, c := range map[string]struct{ raw, shown, secret string }{
		"xiaomi": {`{"app_secret":"xm-secret-value","package_name":"com.example.app","region":"india"}`, "package com.example.app, region india", "xm-secret-value"},
		"oppo":   {`{"app_key":"op-key","master_secret":"op-secret-value","region":"global","channel_id":"general"}`, "app key op-key, region global", "op-secret-value"},
		"vivo":   {`{"app_id":"10004","app_key":"vv-key","app_secret":"vv-secret-value"}`, "app 10004, key vv-key", "vv-secret-value"},
		"honor":  {`{"app_id":"10005","client_id":"20005","client_secret":"ho-secret-value"}`, "app 10005, client 20005", "ho-secret-value"},
	} {
		file := filepath.Join(dir, name+".json")
		_ = os.WriteFile(file, []byte(c.raw), 0o600)
		var out bytes.Buffer
		if err := Run(context.Background(), []string{"admin", "set-credential", dev.String(), name, file}, &out, &out); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !strings.Contains(out.String(), c.shown) || strings.Contains(out.String(), c.secret) {
			t.Fatalf("%s output: %q", name, out.String())
		}
		if got, err := credentials.New(st, ring).Load(context.Background(), dev, name); err != nil || string(got) != c.raw {
			t.Fatalf("%s: stored credential differs: %v", name, err)
		}
		bad := filepath.Join(dir, name+"-bad.json")
		_ = os.WriteFile(bad, []byte(`{}`), 0o600)
		if err := Run(context.Background(), []string{"admin", "set-credential", dev.String(), name, bad}, io.Discard, io.Discard); err == nil {
			t.Fatalf("%s: an empty credential was accepted", name)
		}
	}
}

func TestAdminPushServers(t *testing.T) {
	st := storetest.Get(t)
	t.Setenv("REZIFY_QUEUE_DRIVER", "memory")
	t.Setenv("REZIFY_DATABASE_URL", storetest.URL(t))
	host := "ntfy-" + strings.ReplaceAll(uuid.NewString()[:8], "-", "") + ".example.org"
	run := func(args ...string) (string, error) {
		var out bytes.Buffer
		err := Run(context.Background(), append([]string{"admin"}, args...), &out, &out)
		return out.String(), err
	}
	if out, err := run("allow-push-server", strings.ToUpper(host), "reviewed", "by", "ops"); err != nil || !strings.Contains(out, host) {
		t.Fatalf("allow: %q %v", out, err)
	}
	if out, err := run("list-push-servers"); err != nil || !strings.Contains(out, host) || !strings.Contains(out, "reviewed by ops") {
		t.Fatalf("list: %q %v", out, err)
	}
	if _, err := run("allow-push-server", "localhost"); err == nil {
		t.Fatal("a bad host was allowed")
	}
	if _, err := run("revoke-push-server", host); err != nil {
		t.Fatal(err)
	}
	if out, _ := run("list-push-servers"); strings.Contains(out, host) {
		t.Fatalf("revoked server still listed: %q", out)
	}
	if _, err := run("revoke-push-server", host); err == nil {
		t.Fatal("revoking twice succeeded")
	}
	_ = st
}

func TestAdminGenerateAndSetVAPID(t *testing.T) {
	st := storetest.Get(t)
	key := secrets.GenerateKey()
	t.Setenv("REZIFY_QUEUE_DRIVER", "memory")
	t.Setenv("REZIFY_DATABASE_URL", storetest.URL(t))
	t.Setenv("REZIFY_MASTER_KEYS", "1:"+key)
	dev, _ := storetest.NewEnvs(t, st)
	file := filepath.Join(t.TempDir(), "vapid.json")
	var out bytes.Buffer
	if err := Run(context.Background(), []string{"admin", "generate-vapid", "mailto:ops@example.com", file}, &out, &out); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(file) //nolint:gosec // the test's own file
	var c struct {
		PublicKey  string `json:"public_key"`
		PrivateKey string `json:"private_key"`
	}
	_ = json.Unmarshal(raw, &c)
	if c.PrivateKey == "" || strings.Contains(out.String(), c.PrivateKey) || !strings.Contains(out.String(), c.PublicKey) {
		t.Fatalf("output must show the public key and never the private one: %q", out.String())
	}
	if fi, _ := os.Stat(file); fi.Mode().Perm() != 0o600 {
		t.Fatalf("file mode %v, want 0600", fi.Mode().Perm())
	}
	if err := Run(context.Background(), []string{"admin", "generate-vapid", "mailto:ops@example.com", file}, io.Discard, io.Discard); err == nil {
		t.Fatal("overwrote an existing key file")
	}
	if after, _ := os.ReadFile(file); !bytes.Equal(after, raw) { //nolint:gosec // the test's own file
		t.Fatal("the existing key file changed")
	}
	if err := Run(context.Background(), []string{"admin", "generate-vapid", "ops@example.com", filepath.Join(t.TempDir(), "x.json")}, io.Discard, io.Discard); err == nil {
		t.Fatal("generated a key with a subject that is not a URL")
	}
	out.Reset()
	if err := Run(context.Background(), []string{"admin", "set-credential", dev.String(), "webpush", file}, &out, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), c.PublicKey) || strings.Contains(out.String(), c.PrivateKey) {
		t.Fatalf("output: %q", out.String())
	}
	ring, _ := secrets.ParseKeyRing("1:" + key)
	if got, err := credentials.New(st, ring).Load(context.Background(), dev, "webpush"); err != nil || !bytes.Equal(got, raw) {
		t.Fatalf("stored credential differs: %v", err)
	}
}
