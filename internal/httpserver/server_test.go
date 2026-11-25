package httpserver

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestHealthRoutes(t *testing.T) {
	r := NewRouter(Options{Logger: slog.New(slog.DiscardHandler)})
	for _, path := range []string{"/healthz", "/readyz"} {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Errorf("%s = %d", path, rec.Code)
		}
	}
}

func TestUnknownRouteIs404(t *testing.T) {
	r := NewRouter(Options{Logger: slog.New(slog.DiscardHandler)})
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/nope", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("code = %d", rec.Code)
	}
}

func TestAccessLogOmitsQueryString(t *testing.T) {
	var buf bytes.Buffer
	r := NewRouter(Options{Logger: slog.New(slog.NewJSONHandler(&buf, nil))})
	r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/healthz?token=abc123", nil))
	if !strings.Contains(buf.String(), `"path":"/healthz"`) {
		t.Fatalf("access log missing path: %s", buf.String())
	}
	if strings.Contains(buf.String(), "abc123") {
		t.Fatalf("access log leaks the query string: %s", buf.String())
	}
}

func TestRequestIDIsRandomAndHidesHost(t *testing.T) {
	var buf bytes.Buffer
	r := NewRouter(Options{Logger: slog.New(slog.NewJSONHandler(&buf, nil))})
	host, _ := os.Hostname()
	seen := map[string]bool{}
	for range 3 {
		buf.Reset()
		req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
		req.Header.Set("X-Request-Id", "client-chosen")
		r.ServeHTTP(httptest.NewRecorder(), req)
		var line struct {
			ReqID string `json:"req_id"`
		}
		if err := json.Unmarshal(buf.Bytes(), &line); err != nil {
			t.Fatal(err)
		}
		if len(line.ReqID) != 32 || line.ReqID == "client-chosen" || (host != "" && strings.Contains(line.ReqID, host)) {
			t.Fatalf("bad request id %q", line.ReqID)
		}
		seen[line.ReqID] = true
	}
	if len(seen) != 3 {
		t.Fatal("request ids repeat")
	}
}

func TestServerHasTimeouts(t *testing.T) {
	s := New(Options{Addr: ":0", Logger: slog.New(slog.DiscardHandler)})
	if s.ReadHeaderTimeout == 0 || s.ReadTimeout == 0 || s.WriteTimeout == 0 || s.IdleTimeout == 0 {
		t.Fatalf("missing timeouts: %+v", s)
	}
}

func TestPanicIsLoggedWithoutItsValue(t *testing.T) {
	var buf bytes.Buffer
	r := NewRouter(Options{Logger: slog.New(slog.NewJSONHandler(&buf, nil))})
	r.Get("/boom", func(http.ResponseWriter, *http.Request) { panic("token=secret-in-panic") })
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/boom", nil))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("code = %d", rec.Code)
	}
	logs := buf.String()
	if !strings.Contains(logs, `"msg":"handler panicked"`) || !strings.Contains(logs, `"status":500`) {
		t.Fatalf("panic or access log line missing: %s", logs)
	}
	if strings.Contains(logs, "secret-in-panic") || strings.Contains(rec.Body.String(), "secret-in-panic") {
		t.Fatalf("panic value leaked: %s %s", logs, rec.Body.String())
	}
}

func TestAccessLogKeepsUserIDsOut(t *testing.T) {
	var buf bytes.Buffer
	api := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	r := NewRouter(Options{Logger: slog.New(slog.NewJSONHandler(&buf, nil)), API: api, APIPrefixes: []string{"/v1/"}})
	r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/v1/environments/e/subscribers/alice@example.com", nil))
	if strings.Contains(buf.String(), "alice") || !strings.Contains(buf.String(), `"status":200`) {
		t.Fatalf("access log: %s", buf.String())
	}
}
