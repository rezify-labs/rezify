// Package tlsserve lets Rezify terminate TLS itself, with certificates from files
// (reloaded when they change) or from an ACME CA such as Let's Encrypt.
package tlsserve

import (
	"bytes"
	"crypto/sha256"
	"crypto/tls"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/google/uuid"
)

// BaseConfig is the TLS policy every mode shares: TLS 1.2 or newer, forward-secret AEAD
// ciphers only on 1.2 (Go fixes the 1.3 suites), and HTTP/2 so gRPC works.
func BaseConfig() *tls.Config {
	return &tls.Config{
		MinVersion: tls.VersionTLS12,
		CipherSuites: []uint16{
			tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256,
			tls.TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384,
			tls.TLS_ECDHE_ECDSA_WITH_CHACHA20_POLY1305_SHA256,
			tls.TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256,
			tls.TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384,
			tls.TLS_ECDHE_RSA_WITH_CHACHA20_POLY1305_SHA256,
		},
		NextProtos: []string{"h2", "http/1.1"},
	}
}

// HSTS tells browsers to use HTTPS only for two years. Subdomains are left alone: they
// may belong to other services of the operator.
func HSTS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Strict-Transport-Security", "max-age=63072000")
		next.ServeHTTP(w, r)
	})
}

// FileCertificate serves a certificate from PEM files and picks up renewed files without a
// restart. Renewal is detected by content, not modification time, so a write that lands
// within one timestamp tick is still noticed. A renewal that does not load (for example a
// half-written file) is logged and the working certificate stays in use. Files are read
// outside the lock, so a slow disk never blocks handshakes.
type FileCertificate struct {
	certFile, keyFile string
	log               *slog.Logger
	interval          time.Duration

	mu        sync.Mutex
	cert      *tls.Certificate
	digest    []byte
	lastCheck time.Time
	checking  bool
}

// NewFileCertificate loads the files once and fails if they do not form a valid pair.
func NewFileCertificate(certFile, keyFile string, log *slog.Logger) (*FileCertificate, error) {
	f := &FileCertificate{certFile: certFile, keyFile: keyFile, log: log, interval: time.Minute}
	cert, digest, err := f.load()
	if err != nil {
		return nil, err
	}
	f.cert, f.digest, f.lastCheck = cert, digest, time.Now()
	return f, nil
}

// load reads both files. Errors name the setting, never the path or the key material.
func (f *FileCertificate) load() (*tls.Certificate, []byte, error) {
	certPEM, err := os.ReadFile(f.certFile)
	if err != nil {
		return nil, nil, errors.New("tls: cannot read REZIFY_TLS_CERT_FILE")
	}
	keyPEM, err := os.ReadFile(f.keyFile)
	if err != nil {
		return nil, nil, errors.New("tls: cannot read REZIFY_TLS_KEY_FILE")
	}
	h := sha256.New()
	h.Write(certPEM)
	h.Write(keyPEM)
	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return nil, h.Sum(nil), errors.New("tls: REZIFY_TLS_CERT_FILE and REZIFY_TLS_KEY_FILE do not hold a valid certificate and key")
	}
	return &cert, h.Sum(nil), nil
}

// GetCertificate is the tls.Config hook. One caller per interval re-reads the files.
func (f *FileCertificate) GetCertificate(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	f.mu.Lock()
	due := !f.checking && time.Since(f.lastCheck) >= f.interval
	if due {
		f.checking, f.lastCheck = true, time.Now()
	}
	current := f.cert
	f.mu.Unlock()
	if due {
		f.reload()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if due {
		return f.cert, nil
	}
	return current, nil
}

func (f *FileCertificate) reload() {
	cert, digest, err := f.load()
	f.mu.Lock()
	defer f.mu.Unlock()
	f.checking = false
	if digest != nil && bytes.Equal(digest, f.digest) {
		return
	}
	if err != nil {
		// Possibly mid-renewal; retry at the next check, never serve a broken pair.
		f.log.Error("tls: certificate files do not load; keeping the current certificate", "err", err)
		return
	}
	f.cert, f.digest = cert, digest
	f.log.Info("tls: certificate reloaded")
}

func newID() uuid.UUID { return uuid.Must(uuid.NewV7()) }
