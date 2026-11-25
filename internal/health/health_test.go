package health

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

var quiet = slog.New(slog.DiscardHandler)

func get(t *testing.T, h http.Handler) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	return rec
}

func TestLiveness(t *testing.T) {
	rec := get(t, Liveness())
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"ok"`) {
		t.Fatalf("got %d %s", rec.Code, rec.Body.String())
	}
}

func TestReadinessAllPass(t *testing.T) {
	ok := func(context.Context) error { return nil }
	rec := get(t, Readiness([]Check{{"db", ok}, {"redis", ok}}, time.Second, quiet))
	if rec.Code != http.StatusOK {
		t.Fatalf("code = %d", rec.Code)
	}
}

func TestReadinessFailureHidesErrorText(t *testing.T) {
	bad := func(context.Context) error { return errors.New("dial postgres://admin:hunter2@db") }
	rec := get(t, Readiness([]Check{{"db", bad}}, time.Second, quiet))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("code = %d", rec.Code)
	}
	var body struct {
		Status string            `json:"status"`
		Checks map[string]string `json:"checks"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Status != "fail" || body.Checks["db"] != "fail" {
		t.Fatalf("body = %+v", body)
	}
	if strings.Contains(rec.Body.String(), "hunter2") {
		t.Fatal("readiness response leaks the check error")
	}
}

func TestReadinessTimesOutHangingCheck(t *testing.T) {
	hang := func(ctx context.Context) error { <-make(chan struct{}); return nil }
	start := time.Now()
	rec := get(t, Readiness([]Check{{"slow", hang}}, 100*time.Millisecond, quiet))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("code = %d", rec.Code)
	}
	if time.Since(start) > time.Second {
		t.Fatal("readiness waited for a hanging check")
	}
}

func TestReadinessLogNeverContainsErrorText(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&buf, nil))
	bad := func(context.Context) error { return errors.New("dial postgres://admin:hunter2@db") }
	get(t, Readiness([]Check{{"db", bad}}, time.Second, log))
	if !strings.Contains(buf.String(), `"check":"db"`) {
		t.Fatalf("failure not logged: %s", buf.String())
	}
	if strings.Contains(buf.String(), "hunter2") {
		t.Fatalf("log leaks the check error: %s", buf.String())
	}
}

func TestReadinessRunsChecksAtMostOncePerSecond(t *testing.T) {
	var runs atomic.Int32
	h := Readiness([]Check{{"db", func(context.Context) error { runs.Add(1); return nil }}}, time.Second, quiet)
	for range 20 {
		get(t, h)
	}
	if runs.Load() != 1 {
		t.Fatalf("checks ran %d times for 20 rapid requests, want 1", runs.Load())
	}
}
