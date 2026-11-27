package dashboardui

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Every answer carries the CSP; a dashboard not built yet says so; writes are refused.
func TestHeadersAndFallbacks(t *testing.T) {
	h := Handler()
	for _, c := range []struct{ method, path string }{{"GET", "/"}, {"GET", "/setup"}, {"POST", "/"}, {"GET", "/assets/missing.js"}} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(c.method, c.path, nil))
		if csp := rec.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'self'") || !strings.Contains(csp, "frame-ancestors 'none'") {
			t.Errorf("%s %s: CSP %q", c.method, c.path, csp)
		}
		if rec.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s %s: no nosniff", c.method, c.path)
		}
		switch {
		case c.method == "POST" && rec.Code != http.StatusMethodNotAllowed:
			t.Errorf("POST: %d", rec.Code)
		case c.method == "GET" && rec.Code != http.StatusOK && rec.Code != http.StatusServiceUnavailable && rec.Code != http.StatusNotFound:
			t.Errorf("%s: %d", c.path, rec.Code)
		}
	}
}
