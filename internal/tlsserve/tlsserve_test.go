package tlsserve

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var quiet = slog.New(slog.DiscardHandler)

// writeCert writes a self-signed certificate for "rezify.test" and returns it as a pool.
func writeCert(t *testing.T, dir string, serial int64) *x509.CertPool {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(serial), Subject: pkix.Name{CommonName: "rezify.test"},
		DNSNames: []string{"rezify.test"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IsCA: true, BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	kb, _ := x509.MarshalECPrivateKey(key)
	write := func(name string, block *pem.Block) {
		tmp := filepath.Join(dir, name+".tmp")
		if err := os.WriteFile(tmp, pem.EncodeToMemory(block), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(tmp, filepath.Join(dir, name)); err != nil { // atomic, as cert managers do
			t.Fatal(err)
		}
	}
	write("cert.pem", &pem.Block{Type: "CERTIFICATE", Bytes: der})
	write("key.pem", &pem.Block{Type: "EC PRIVATE KEY", Bytes: kb})
	cert, _ := x509.ParseCertificate(der)
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	return pool
}

// serve runs an HTTPS server with cfg and returns its address.
func serve(t *testing.T, cfg *tls.Config) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{
		Handler:           HSTS(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") })),
		TLSConfig:         cfg,
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() { _ = srv.ServeTLS(ln, "", "") }()
	t.Cleanup(func() { _ = srv.Close() })
	return ln.Addr().String()
}

func fileConfig(t *testing.T, dir string) (*tls.Config, *FileCertificate) {
	t.Helper()
	fc, err := NewFileCertificate(filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem"), quiet)
	if err != nil {
		t.Fatal(err)
	}
	cfg := BaseConfig()
	cfg.GetCertificate = fc.GetCertificate
	return cfg, fc
}

func TestModernHandshakeWithHTTP2AndHSTS(t *testing.T) {
	dir := t.TempDir()
	pool := writeCert(t, dir, 1)
	cfg, _ := fileConfig(t, dir)
	addr := serve(t, cfg)
	client := &http.Client{Transport: &http.Transport{
		TLSClientConfig:   &tls.Config{RootCAs: pool, ServerName: "rezify.test", MinVersion: tls.VersionTLS12},
		ForceAttemptHTTP2: true,
	}}
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://"+addr, nil)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.ProtoMajor != 2 {
		t.Errorf("negotiated HTTP/%d, want HTTP/2 (gRPC needs it)", resp.ProtoMajor)
	}
	if resp.TLS.Version != tls.VersionTLS13 {
		t.Errorf("TLS version %x, want 1.3", resp.TLS.Version)
	}
	if hsts := resp.Header.Get("Strict-Transport-Security"); hsts != "max-age=63072000" {
		t.Errorf("HSTS = %q", hsts)
	}
}

func handshake(t *testing.T, addr string, pool *x509.CertPool, mod func(*tls.Config)) error {
	t.Helper()
	cfg := &tls.Config{RootCAs: pool, ServerName: "rezify.test"} //nolint:gosec // versions set per case below
	mod(cfg)
	conn, err := tls.Dial("tcp", addr, cfg)
	if err == nil {
		_ = conn.Close()
	}
	return err
}

func TestRejectsOutdatedProtocolsAndCiphers(t *testing.T) {
	dir := t.TempDir()
	pool := writeCert(t, dir, 1)
	cfg, _ := fileConfig(t, dir)
	addr := serve(t, cfg)
	// The server must refuse the version itself (a protocol_version alert), not merely
	// fail to find a shared cipher, or lowering MinVersion would go unnoticed.
	err := handshake(t, addr, pool, func(c *tls.Config) { c.MinVersion, c.MaxVersion = tls.VersionTLS10, tls.VersionTLS11 })
	if err == nil || !strings.Contains(err.Error(), "protocol version") {
		t.Errorf("TLS 1.1 client: err = %v, want a protocol version refusal", err)
	}
	cbc := func(c *tls.Config) {
		c.MinVersion, c.MaxVersion = tls.VersionTLS12, tls.VersionTLS12
		c.CipherSuites = []uint16{tls.TLS_ECDHE_ECDSA_WITH_AES_128_CBC_SHA} //nolint:gosec // proving the server refuses it
	}
	if err := handshake(t, addr, pool, cbc); err == nil {
		t.Error("TLS 1.2 CBC cipher accepted")
	}
	if err := handshake(t, addr, pool, func(c *tls.Config) { c.MinVersion, c.MaxVersion = tls.VersionTLS12, tls.VersionTLS12 }); err != nil {
		t.Errorf("TLS 1.2 with a modern cipher refused: %v", err)
	}
}

func servedSerial(t *testing.T, fc *FileCertificate) int64 {
	t.Helper()
	c, err := fc.GetCertificate(&tls.ClientHelloInfo{ServerName: "rezify.test"})
	if err != nil {
		t.Fatal(err)
	}
	leaf, _ := x509.ParseCertificate(c.Certificate[0])
	return leaf.SerialNumber.Int64()
}

func TestRenewedFilesAreServedWithoutRestart(t *testing.T) {
	dir := t.TempDir()
	writeCert(t, dir, 1)
	_, fc := fileConfig(t, dir)
	fc.interval = 0 // check on every handshake in tests
	if got := servedSerial(t, fc); got != 1 {
		t.Fatalf("serial %d, want 1", got)
	}
	time.Sleep(20 * time.Millisecond) // a newer modification time
	writeCert(t, dir, 2)
	if got := servedSerial(t, fc); got != 2 {
		t.Fatalf("after renewal serial %d, want 2", got)
	}
}

func TestBrokenRenewalKeepsTheWorkingCertificate(t *testing.T) {
	dir := t.TempDir()
	writeCert(t, dir, 1)
	_, fc := fileConfig(t, dir)
	fc.interval = 0
	time.Sleep(20 * time.Millisecond)
	if err := os.WriteFile(filepath.Join(dir, "cert.pem"), []byte("half-written"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := servedSerial(t, fc); got != 1 {
		t.Fatalf("serial %d after a broken renewal, want the old certificate (1)", got)
	}
}

func TestStartupFailsOnBadFiles(t *testing.T) {
	dir := t.TempDir()
	if _, err := NewFileCertificate(filepath.Join(dir, "missing.pem"), filepath.Join(dir, "key.pem"), quiet); err == nil {
		t.Fatal("missing certificate accepted")
	}
	writeCert(t, dir, 1)
	if err := os.WriteFile(filepath.Join(dir, "key.pem"), []byte("not a key"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewFileCertificate(filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem"), quiet); err == nil {
		t.Fatal("bad key accepted")
	}
}

// Renewal is detected by content: a rewrite that keeps the same modification time (as can
// happen within one timestamp tick) is still picked up.
func TestRenewalWithUnchangedModTimeIsNoticed(t *testing.T) {
	dir := t.TempDir()
	writeCert(t, dir, 1)
	_, fc := fileConfig(t, dir)
	fc.interval = 0
	certInfo, _ := os.Stat(filepath.Join(dir, "cert.pem"))
	keyInfo, _ := os.Stat(filepath.Join(dir, "key.pem"))
	writeCert(t, dir, 2)
	_ = os.Chtimes(filepath.Join(dir, "cert.pem"), certInfo.ModTime(), certInfo.ModTime())
	_ = os.Chtimes(filepath.Join(dir, "key.pem"), keyInfo.ModTime(), keyInfo.ModTime())
	if got := servedSerial(t, fc); got != 2 {
		t.Fatalf("serial %d, want 2", got)
	}
}
