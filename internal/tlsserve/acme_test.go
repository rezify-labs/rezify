package tlsserve

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"net/http"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/rezify-labs/rezify/internal/secrets"
	"github.com/rezify-labs/rezify/internal/store/db"
	"github.com/rezify-labs/rezify/internal/store/storetest"
)

// pebbleImage is Let's Encrypt's test CA, pinned by digest.
const pebbleImage = "ghcr.io/letsencrypt/pebble:2.10.1@sha256:ddf230642b1a584f519f32e347de1b05a6e4c1f6c35c1863b33effeab5f78199"

// startPebble runs a test CA that skips domain validation, so issuance can be tested
// without a public DNS name.
func startPebble(t *testing.T) string {
	t.Helper()
	if testing.Short() {
		t.Skip("needs Docker")
	}
	ctx := context.Background()
	ctr, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{
			Image:        pebbleImage,
			ExposedPorts: []string{"14000/tcp"},
			Env:          map[string]string{"PEBBLE_VA_ALWAYS_VALID": "1", "PEBBLE_VA_NOSLEEP": "1", "PEBBLE_WFE_NONCEREJECT": "0"},
			WaitingFor:   wait.ForListeningPort("14000/tcp").WithStartupTimeout(60 * time.Second),
		},
		Started: true,
	})
	if err != nil {
		t.Fatalf("start pebble: %v", err)
	}
	t.Cleanup(func() { _ = ctr.Terminate(ctx) })
	ep, err := ctr.PortEndpoint(ctx, "14000/tcp", "https")
	if err != nil {
		t.Fatal(err)
	}
	return ep + "/dir"
}

// pebbleClient trusts Pebble's self-signed API certificate; this is test-only.
func pebbleClient() *http.Client {
	return &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // local test CA
	}}
}

func TestACMEIssuesSharesAndEncryptsCertificates(t *testing.T) {
	dir := startPebble(t)
	st := storetest.Get(t)
	keys, _ := secrets.ParseKeyRing("1:" + secrets.GenerateKey())
	domain := "rezify-" + time.Now().Format("150405.000000") + ".test"
	newInstance := func() *tls.Config {
		cfg, err := ACMEConfig(ACMEOptions{Domains: []string{domain}, DirectoryURL: dir, HTTPClient: pebbleClient(), Cache: NewDBCache(st, keys)})
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}

	first, err := newInstance().GetCertificate(&tls.ClientHelloInfo{ServerName: domain, SupportedProtos: []string{"h2"}})
	if err != nil {
		t.Fatalf("issuance: %v", err)
	}
	leaf, _ := x509.ParseCertificate(first.Certificate[0])
	if leaf.Subject.CommonName != domain && (len(leaf.DNSNames) == 0 || leaf.DNSNames[0] != domain) {
		t.Fatalf("certificate is for %v", leaf.DNSNames)
	}

	// A second instance gets the same certificate from the shared cache, not a new one.
	second, err := newInstance().GetCertificate(&tls.ClientHelloInfo{ServerName: domain, SupportedProtos: []string{"h2"}})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(first.Certificate[0], second.Certificate[0]) {
		t.Fatal("second instance obtained a new certificate instead of using the cache")
	}

	// Private keys are stored sealed.
	var sealed []byte
	if err := st.Admin(context.Background(), func(q *db.Queries) error {
		var err error
		// autocert names ECDSA certificates after the domain and RSA ones domain+"+rsa".
		for _, name := range []string{domain, domain + "+rsa"} {
			if sealed, err = q.GetTLSCache(context.Background(), name); err == nil {
				return nil
			}
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(sealed, []byte("PRIVATE KEY")) || bytes.Contains(sealed, []byte("BEGIN")) {
		t.Fatal("certificate cache stores PEM in clear")
	}
}

func TestACMERefusesUnconfiguredNames(t *testing.T) {
	dir := startPebble(t)
	st := storetest.Get(t)
	keys, _ := secrets.ParseKeyRing("1:" + secrets.GenerateKey())
	cfg, err := ACMEConfig(ACMEOptions{Domains: []string{"push.example.test"}, DirectoryURL: dir, HTTPClient: pebbleClient(), Cache: NewDBCache(st, keys)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cfg.GetCertificate(&tls.ClientHelloInfo{ServerName: "attacker-chosen.test"}); err == nil {
		t.Fatal("a certificate was requested for a name that is not configured")
	}
}

func TestCacheRotation(t *testing.T) {
	st := storetest.Get(t)
	ctx := context.Background()
	oldKey, newKey := secrets.GenerateKey(), secrets.GenerateKey()
	before, _ := secrets.ParseKeyRing("1:" + oldKey)
	name := "rotate-" + time.Now().Format("150405.000000")
	if err := NewDBCache(st, before).Put(ctx, name, []byte("account key")); err != nil {
		t.Fatal(err)
	}
	during, _ := secrets.ParseKeyRing("2:" + newKey + ",1:" + oldKey)
	if n, err := NewDBCache(st, during).Rotate(ctx); err != nil || n < 1 {
		t.Fatalf("Rotate = %d, %v", n, err)
	}
	after, _ := secrets.ParseKeyRing("2:" + newKey)
	got, err := NewDBCache(st, after).Get(ctx, name)
	if err != nil || string(got) != "account key" {
		t.Fatalf("Get after rotation = %q, %v", got, err)
	}
}
