package tlsserve

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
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
		cfg, err := ACMEConfig(ACMEOptions{Domains: []string{domain}, DirectoryURL: dir, HTTPClient: pebbleClient(), Cache: NewDBCache(st, keys, quiet)})
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}

	// A modern client: autocert picks an ECDSA certificate, the common case.
	hello := func() *tls.ClientHelloInfo {
		return &tls.ClientHelloInfo{
			ServerName: domain, SupportedProtos: []string{"h2"},
			SignatureSchemes: []tls.SignatureScheme{tls.ECDSAWithP256AndSHA256},
			SupportedCurves:  []tls.CurveID{tls.CurveP256},
			CipherSuites:     []uint16{tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256},
		}
	}
	first, err := newInstance().GetCertificate(hello())
	if err != nil {
		t.Fatalf("issuance: %v", err)
	}
	leaf, _ := x509.ParseCertificate(first.Certificate[0])
	if len(leaf.DNSNames) == 0 || leaf.DNSNames[0] != domain || leaf.PublicKeyAlgorithm != x509.ECDSA {
		t.Fatalf("certificate is for %v with %v keys, want ECDSA for %s", leaf.DNSNames, leaf.PublicKeyAlgorithm, domain)
	}

	// A second instance gets the same certificate from the shared cache, not a new one.
	second, err := newInstance().GetCertificate(hello())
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
		sealed, err = q.GetTLSCache(context.Background(), domain) // autocert's name for an ECDSA certificate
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
	cfg, err := ACMEConfig(ACMEOptions{Domains: []string{"push.example.test"}, DirectoryURL: dir, HTTPClient: pebbleClient(), Cache: NewDBCache(st, keys, quiet)})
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
	if err := NewDBCache(st, before, quiet).Put(ctx, name, []byte("account key")); err != nil {
		t.Fatal(err)
	}
	during, _ := secrets.ParseKeyRing("2:" + newKey + ",1:" + oldKey)
	// Other tests leave entries sealed under their own throwaway keys in the shared
	// database; those are reported through ErrIncomplete (TestRotateReportsUnreadableEntries).
	if n, err := NewDBCache(st, during, quiet).Rotate(ctx, "test"); (err != nil && !errors.Is(err, ErrIncomplete)) || n < 1 {
		t.Fatalf("Rotate = %d, %v", n, err)
	}
	after, _ := secrets.ParseKeyRing("2:" + newKey)
	got, err := NewDBCache(st, after, quiet).Get(ctx, name)
	if err != nil || string(got) != "account key" {
		t.Fatalf("Get after rotation = %q, %v", got, err)
	}
}

// Security review M1: a hello offering only acme-tls/1 took autocert's challenge path for
// any server name and read the database each time.
func TestUnknownNamesNeverReachTheDatabase(t *testing.T) {
	st := storetest.Get(t)
	keys, _ := secrets.ParseKeyRing("1:" + secrets.GenerateKey())
	cache := NewDBCache(st, keys, quiet)
	cfg, err := ACMEConfig(ACMEOptions{Domains: []string{"push.example.test"}, DirectoryURL: "https://127.0.0.1:1/dir", Cache: cache})
	if err != nil {
		t.Fatal(err)
	}
	for i := range 50 {
		name := "f" + time.Now().Format("150405.000000") + string(rune('a'+i%26)) + ".attacker.test"
		for _, protos := range [][]string{{"acme-tls/1"}, {"h2"}, nil} {
			if _, err := cfg.GetCertificate(&tls.ClientHelloInfo{ServerName: name, SupportedProtos: protos}); err == nil {
				t.Fatal("handshake for an unknown name succeeded")
			}
		}
	}
	if n := cache.reads.Load(); n != 0 {
		t.Fatalf("150 hellos for unknown names caused %d database reads, want 0", n)
	}
}

// Security review M2: an entry sealed under a master key that is no longer configured
// must be re-issued, not fail every handshake.
func TestUnreadableEntryIsReissued(t *testing.T) {
	dir := startPebble(t)
	st := storetest.Get(t)
	domain := "reissue-" + time.Now().Format("150405.000000") + ".test"
	oldRing, _ := secrets.ParseKeyRing("1:" + secrets.GenerateKey())
	newRing, _ := secrets.ParseKeyRing("2:" + secrets.GenerateKey())
	issue := func(ring *secrets.KeyRing) error {
		cfg, err := ACMEConfig(ACMEOptions{Domains: []string{domain}, DirectoryURL: dir, HTTPClient: pebbleClient(), Cache: NewDBCache(st, ring, quiet)})
		if err != nil {
			return err
		}
		_, err = cfg.GetCertificate(&tls.ClientHelloInfo{ServerName: domain})
		return err
	}
	if err := issue(oldRing); err != nil {
		t.Fatal(err)
	}
	if err := issue(newRing); err != nil {
		t.Fatalf("instance with a replaced master key cannot serve the domain: %v", err)
	}
	n, err := NewDBCache(st, newRing, quiet).Rotate(context.Background(), "test")
	_ = n
	if err != nil && !errors.Is(err, ErrIncomplete) {
		t.Fatal(err)
	}
}

func TestRotateReportsUnreadableEntries(t *testing.T) {
	st := storetest.Get(t)
	ctx := context.Background()
	name := "broken-" + time.Now().Format("150405.000000")
	gone, _ := secrets.ParseKeyRing("1:" + secrets.GenerateKey())
	if err := NewDBCache(st, gone, quiet).Put(ctx, name, []byte("x")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = NewDBCache(st, gone, quiet).Delete(ctx, name) })
	other, _ := secrets.ParseKeyRing("2:" + secrets.GenerateKey())
	if _, err := NewDBCache(st, other, quiet).Rotate(ctx, "test"); !errors.Is(err, ErrIncomplete) {
		t.Fatalf("Rotate with an unreadable entry: err = %v, want ErrIncomplete", err)
	}
}
