// Package tlsserve lets Rezify terminate TLS itself, with certificates from files
// (reloaded when they change) or from an ACME CA such as Let's Encrypt.
package tlsserve

import (
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"sync"
	"time"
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
// restart. A renewal that does not load (for example a half-written file) is logged and
// the working certificate stays in use.
type FileCertificate struct {
	certFile, keyFile string
	log               *slog.Logger
	interval          time.Duration

	mu        sync.Mutex
	cert      *tls.Certificate
	certMod   time.Time
	keyMod    time.Time
	lastCheck time.Time
}

// NewFileCertificate loads the files once and fails if they do not form a valid pair.
func NewFileCertificate(certFile, keyFile string, log *slog.Logger) (*FileCertificate, error) {
	f := &FileCertificate{certFile: certFile, keyFile: keyFile, log: log, interval: time.Minute}
	cm, km, err := f.modTimes()
	if err != nil {
		return nil, err
	}
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return nil, errors.New("tls: REZIFY_TLS_CERT_FILE and REZIFY_TLS_KEY_FILE do not hold a valid certificate and key")
	}
	f.cert, f.certMod, f.keyMod, f.lastCheck = &cert, cm, km, time.Now()
	return f, nil
}

func (f *FileCertificate) modTimes() (time.Time, time.Time, error) {
	c, err := os.Stat(f.certFile)
	if err != nil {
		return time.Time{}, time.Time{}, fmt.Errorf("tls: cannot read REZIFY_TLS_CERT_FILE: %w", errors.Unwrap(err))
	}
	k, err := os.Stat(f.keyFile)
	if err != nil {
		return time.Time{}, time.Time{}, fmt.Errorf("tls: cannot read REZIFY_TLS_KEY_FILE: %w", errors.Unwrap(err))
	}
	return c.ModTime(), k.ModTime(), nil
}

// GetCertificate is the tls.Config hook. It checks the files at most once per interval.
func (f *FileCertificate) GetCertificate(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if time.Since(f.lastCheck) >= f.interval {
		f.lastCheck = time.Now()
		f.reloadIfChanged()
	}
	return f.cert, nil
}

func (f *FileCertificate) reloadIfChanged() {
	cm, km, err := f.modTimes()
	if err != nil {
		f.log.Error("tls: certificate files unreadable; keeping the current certificate", "err", err)
		return
	}
	if cm.Equal(f.certMod) && km.Equal(f.keyMod) {
		return
	}
	cert, err := tls.LoadX509KeyPair(f.certFile, f.keyFile)
	if err != nil {
		// Possibly mid-renewal; retry at the next check, never serve a broken pair.
		f.log.Error("tls: renewed certificate does not load; keeping the current certificate")
		return
	}
	f.cert, f.certMod, f.keyMod = &cert, cm, km
	f.log.Info("tls: certificate reloaded")
}
